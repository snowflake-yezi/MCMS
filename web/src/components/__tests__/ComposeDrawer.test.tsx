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
  fireEvent.click(screen.getByText('Replace'))
  expect(input.list?.options).toHaveLength(0)
  await waitFor(() => expect(input.list?.options[0]?.value).toBe('new-2@example.org'))
  fireEvent.click(screen.getByText('Session'))
  expect(input.list?.options).toHaveLength(0)
  await waitFor(() => expect(input.list?.options[0]?.value).toBe('new-3@example.org'))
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
    await act(async () => { resolve({ mailboxes: [box] }); await vi.advanceTimersByTimeAsync(20) })
    await act(() => vi.advanceTimersByTimeAsync(1500))
    expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/drafts/draft'), 'PUT', expect.objectContaining({ text: 'early edit' }))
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
