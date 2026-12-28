import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'
import { setActiveSessionKey } from '../../api/client'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { MailboxesPage } from '../MailboxesPage'

const domain = { id: 'd1', name: 'example.org', enabled: true, allocationEnabled: true }
const domains = [
  { ...domain, id: 'd2', name: 'other.test' },
  { ...domain, id: 'd3', name: 'closed.test', allocationEnabled: false },
  { ...domain, id: 'd4', name: 'paused.test', enabled: false },
  domain,
]
const batchPath = '/api/v1/admin/mailboxes/batch'
const button = (name: string) => screen.getByRole('button', { name })
const change = (input: HTMLElement, value: string) => fireEvent.change(input, { target: { value } })
const account = { address: 'team123@example.org', password: 'sample-credential-01' }
const success = { results: [account], created: 1, failed: 0 }
const managed = ['closed.test', 'paused.test', 'example.org']

afterEach(() => {
  setActiveSessionKey('')
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function openPage(respond: () => unknown, allowedDomains: string[] | undefined = managed) {
  setActiveSessionKey('test-session')
  const progress = vi.fn<() => unknown>(() => new Response(null, { status: 204 }))
  const requests = mockApi((url, method) => {
    if (url.pathname.endsWith('/domains')) return { domains }
    if (url.pathname === batchPath + '/progress') return progress()
    if (method === 'POST') return respond()
    return { mailboxes: [] }
  })
  const fetchSpy = vi.fn(fetch)
  vi.stubGlobal('fetch', fetchSpy)
  const view = renderConsole(<MailboxesPage username="scoped" allowedDomains={allowedDomains} />, '/mailboxes')
  const posts = () => fetchSpy.mock.calls.filter(([, options]) => options?.method === 'POST')
  const polls = () => fetchSpy.mock.calls.filter(([url]) => String(url).startsWith(batchPath + '/progress'))
  return { ...view, user: userEvent.setup(), posts, requests, progress, polls }
}

async function openForm(user: ReturnType<typeof userEvent.setup>, count = '1') {
  await screen.findByRole('option', { name: /example.org/ })
  await user.click(button('批量创建'))
  const dialog = within(screen.getByRole('dialog', { name: '批量创建邮箱' }))
  change(dialog.getByLabelText('创建数量'), count)
  return dialog
}

it('limits selection to authorized active allocation domains, and validates count and prefix', async () => {
  const { user, posts } = openPage(() => success)
  const dialog = await openForm(user)
  const select = dialog.getByLabelText('所属域名')
  expect(select).toHaveFocus()
  expect(within(select).getAllByRole('option').map(option => option.textContent)).toEqual(['example.org'])
  expect(dialog.getByRole('radio', { name: '独立随机密码' })).toBeChecked()
  expect(dialog.queryByLabelText('本批统一密码')).toBeNull()
  const count = dialog.getByLabelText('创建数量')
  const prefix = dialog.getByLabelText(/邮箱前缀/)
  expect(prefix).toHaveValue('')
  expect(dialog.getByText('k7p3x9ma').parentElement).toHaveTextContent('k7p3x9ma@example.org')
  const submit = button('确认批量创建')
  for (const value of ['', '0', '5001', '1.5', '-1', '1e1']) {
    change(count, value)
    expect(submit).toBeDisabled()
  }
  change(count, '5000')
  for (const value of ['TEST', '测试', 'abc-', 'a b', 'x'.repeat(17)]) {
    change(prefix, value)
    expect(submit).toBeDisabled()
  }
  change(prefix, 'abc1234567890123')
  expect(dialog.getByText('k7p3x9ma').parentElement).toHaveTextContent('abc1234567890123k7p3x9ma@example.org')
  expect(submit).toBeEnabled()
  submit.focus()
  await user.tab()
  expect(button('关闭弹窗')).toHaveFocus()
  await user.tab({ shift: true })
  expect(submit).toHaveFocus()
  await user.keyboard('{Escape}')
  expect(button('批量创建')).toHaveFocus()
  expect(posts()).toHaveLength(0)
})

it('validates the shared password and clears it when switching back to random credentials', async () => {
  const { user, posts } = openPage(() => success)
  const dialog = await openForm(user)
  const shared = dialog.getByRole('radio', { name: '统一密码' })
  const submit = button('确认批量创建')
  await user.click(shared)
  const input = dialog.getByLabelText('本批统一密码')
  expect(input).toHaveAttribute('type', 'password')
  expect(submit).toBeDisabled()
  for (const value of ['x'.repeat(11), ' '.repeat(12), 'x'.repeat(129), 'x'.repeat(12) + '\0']) {
    change(input, value)
    expect(submit).toBeDisabled()
  }
  for (const length of [12, 128]) {
    change(input, '🔑'.repeat(length))
    expect(submit).toBeEnabled()
  }
  change(input, '=' + crypto.randomUUID())
  expect(dialog.getByText(/只能导出 JSON/)).toBeVisible()
  input.focus()
  await user.keyboard('{Enter}')
  expect(posts()).toHaveLength(0)
  await user.click(button('显示统一密码'))
  expect(input).toHaveAttribute('type', 'text')
  await user.click(dialog.getByRole('radio', { name: '独立随机密码' }))
  expect(dialog.queryByLabelText('本批统一密码')).toBeNull()
  await user.click(shared)
  expect(dialog.getByLabelText('本批统一密码')).toHaveValue('')
  expect(dialog.getByLabelText('本批统一密码')).toHaveAttribute('type', 'password')
  await user.click(dialog.getByRole('radio', { name: '独立随机密码' }))
  await user.click(submit)
  expect(await screen.findByText('成功 1')).toBeVisible()
  expect(JSON.parse(String(posts()[0][1]?.body))).toEqual({ domain: domain.name, count: 1 })
})

it('exports the locally supplied password only for successes, including a verified retry', async () => {
  const secret = 'test-only-' + crypto.randomUUID()
  const created = vi.fn((_blob: Blob) => 'blob:export')
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = created
    static revokeObjectURL = vi.fn()
  })
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const result = {
    passwordMode: 'shared', created: 1, failed: 1, imapHost: 'imap.example.org', imapPort: 993,
    results: [{ address: account.address }, { address: 'other@example.org', error: '地址冲突' }],
  }
  const { user, posts } = openPage(vi.fn().mockRejectedValueOnce(new TypeError('network failure'))
    .mockReturnValueOnce(Response.json(result, { headers: { 'X-Idempotency-Replayed': 'true' } })))
  const dialog = await openForm(user, '2')
  await user.click(dialog.getByRole('radio', { name: '统一密码' }))
  change(dialog.getByLabelText('本批统一密码'), secret)
  await user.click(button('确认批量创建'))
  await dialog.findByRole('alert')
  expect(dialog.getByLabelText('本批统一密码')).toBeDisabled()
  await user.click(button('重试原批次'))
  expect(await screen.findByText('成功 1')).toBeVisible()
  expect(screen.queryByText(secret)).toBeNull()
  expect(posts()[0][1]?.body).toEqual(posts()[1][1]?.body)
  expect(posts()[0][1]?.headers).toEqual(posts()[1][1]?.headers)
  expect(JSON.parse(String(posts()[0][1]?.body))).toEqual({ domain: domain.name, count: 2, sharedPassword: secret })
  await user.click(button('显示密码'))
  expect(screen.getAllByText(secret)).toHaveLength(1)
  await user.click(button('导出 CSV'))
  await user.click(button('导出 JSON'))
  const files = await Promise.all(created.mock.calls.map(([blob]) => new Promise<string>(resolve => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.readAsText(blob)
  })))
  expect(files[0]).toContain(secret)
  expect(files[0]).not.toContain('other@example.org')
  expect(JSON.parse(files[1])).toEqual([{ email: account.address, password: secret, imap_host: 'imap.example.org', imap_port: 993 }])
  expect(JSON.stringify([localStorage, sessionStorage])).not.toContain(secret)
  await user.click(button('完成'))
  await user.click(button('确认关闭'))
  const reopened = await openForm(user)
  expect(reopened.queryByLabelText('本批统一密码')).toBeNull()
  expect(screen.getByRole('radio', { name: '独立随机密码' })).toBeChecked()
})

it('sends the same credential in every file group and clears it before preparing the next batch', async () => {
  const secret = 'test-only-' + crypto.randomUUID()
  const names = Array.from({ length: 52 }, (_, i) => 'team' + i)
  const ack = (start: number, end: number) => ({
    results: names.slice(start, end).map(n => ({ address: n + '@example.org' })),
    created: end - start, failed: 0, passwordMode: 'shared', canContinue: end - start === 50,
  })
  const { user, posts } = openPage(vi.fn().mockReturnValueOnce(ack(0, 50)).mockReturnValueOnce(ack(50, 51)))
  const dialog = await openForm(user)
  await user.click(button('文件导入'))
  await user.upload(dialog.getByLabelText('邮箱名文件'), new File([names.join('\n')], 'names.txt'))
  await dialog.findByText('team0@example.org')
  change(dialog.getByLabelText('本次数量'), '51')
  await user.click(dialog.getByRole('radio', { name: '统一密码' }))
  change(dialog.getByLabelText('本批统一密码'), secret)
  await user.click(button('确认批量创建'))
  expect(await screen.findByText('成功 51')).toBeVisible()
  expect(posts().map(([, opt]) => JSON.parse(String(opt?.body)).sharedPassword)).toEqual([secret, secret])
  await user.click(button('准备下一批'))
  await user.click(button('确认进入下一批'))
  expect(dialog.getByLabelText('本批统一密码')).toHaveValue('')
  expect(button('确认批量创建')).toBeDisabled()
  expect(posts()).toHaveLength(2)
})

it('checks all shared-password groups against the JSON limit before submitting the first one', async () => {
  const { user, posts } = openPage(() => success)
  const dialog = await openForm(user)
  await user.click(button('文件导入'))
  const names = Array.from({ length: 100 }, (_, i) => i < 50 ? 'team' + i : 'a'.repeat(62) + i)
  await user.upload(dialog.getByLabelText('邮箱名文件'), new File([names.join('\n')], 'names.txt'))
  await dialog.findByText('team0@example.org')
  await user.click(dialog.getByRole('radio', { name: '统一密码' }))
  change(dialog.getByLabelText('本批统一密码'), '\u0001'.repeat(128))
  await user.click(button('确认批量创建'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('4 KiB')
  expect(dialog.getByLabelText('本批统一密码')).toBeEnabled()
  expect(posts()).toHaveLength(0)
})

it('requires confirmation of shared password mode before exposing export options', async () => {
  const { user } = openPage(() => success)
  const dialog = await openForm(user)
  await user.click(dialog.getByRole('radio', { name: '统一密码' }))
  change(dialog.getByLabelText('本批统一密码'), crypto.randomUUID())
  await user.click(button('确认批量创建'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('结果不完整')
  expect(screen.queryByRole('button', { name: '导出 JSON' })).toBeNull()
})

it('shows examples and download links, then makes room for a valid preview', async () => {
  const { user, posts } = openPage(() => success)
  const dialog = await openForm(user)
  await user.click(button('文件导入'))
  const help = dialog.getByText('填写示例与模板下载')
  expect(dialog.getByRole('region', { name: '单列示例' })).toHaveTextContent('alice01')
  expect(dialog.getByRole('region', { name: '双列示例' })).toHaveTextContent('alice02、bob01')
  for (const [id, label] of [['single', '单列'], ['double', '双列']]) {
    for (const ext of ['xlsx', 'csv', 'txt']) {
      const link = dialog.getByRole('link', { name: '下载' + label + ' ' + ext.toUpperCase() + ' 模板' })
      expect(link).toHaveAttribute('download', '邮箱导入-' + label + '模板.' + ext)
      expect(link).toHaveAttribute('href', '/templates/mailbox-' + id + '.' + ext)
    }
  }
  const input = dialog.getByLabelText('邮箱名文件')
  await user.upload(input, new File(['英文名,数字\n'], 'template.csv'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('从第 2 行填写')
  expect(button('确认批量创建')).toBeDisabled()
  await user.upload(input, new File(['英文名,数字\nalice,01'], 'template.csv'))
  expect(await dialog.findByText('alice01@example.org')).toBeVisible()
  expect(dialog.getByText('template.csv')).toBeVisible()
  expect(help.closest('details')).not.toHaveAttribute('open')
  await user.click(help)
  expect(help.closest('details')).toHaveAttribute('open')
  expect(dialog.getByLabelText('本次数量')).toHaveValue(1)
  expect(posts()).toHaveLength(0)
})

it('previews the selected file range and only submits those names, without a random suffix', async () => {
  const { user, posts } = openPage(() => ({
    created: 2, failed: 0, canContinue: false,
    results: ['xalice.02', 'xbob.01'].map(local => ({ address: local + '@example.org', password: 'sample' })),
  }))
  const dialog = await openForm(user)
  change(dialog.getByLabelText(/邮箱前缀/), 'old')
  await user.click(button('文件导入'))
  const submit = button('确认批量创建')
  expect(submit).toBeDisabled()
  await user.upload(dialog.getByLabelText('邮箱名文件'), new File(['英文,数字\nAlice,01\nBob,02\nalice,02'], 'names.csv'))
  expect(await dialog.findByText('alice01@example.org')).toBeVisible()
  expect(dialog.getByLabelText('第一行是表头')).toBeChecked()
  await user.selectOptions(dialog.getByLabelText('生成方式'), 'cross')
  expect(dialog.getByText(/去重后 4 个/)).toBeVisible()
  change(dialog.getByLabelText(/公共前缀/), 'X')
  await user.selectOptions(dialog.getByLabelText('列间分隔符'), '.')
  change(dialog.getByLabelText('起始序号'), '0')
  expect(submit).toBeDisabled()
  change(dialog.getByLabelText('起始序号'), '2')
  change(dialog.getByLabelText('本次数量'), '4')
  expect(submit).toBeDisabled()
  change(dialog.getByLabelText('本次数量'), '2')
  expect(dialog.getByText('xalice.02@example.org')).toBeVisible()
  dialog.getByLabelText('本次数量').focus()
  await user.keyboard('{Enter}')
  expect(posts()).toHaveLength(0)
  await user.click(submit)
  expect(await screen.findByText('成功 2')).toBeVisible()
  expect(screen.getByText(/从第 4 项继续/)).toBeVisible()
  expect(JSON.parse(String(posts()[0][1]?.body))).toEqual({ domain: 'example.org', count: 2, localParts: ['xalice.02', 'xbob.01'] })
  await user.click(button('准备下一批'))
  expect(screen.getByRole('alert')).toHaveTextContent('请先保存本批账号和密码')
  const next = button('确认进入下一批')
  await user.click(next)
  expect(next).not.toBeInTheDocument()
  expect(button('确认批量创建')).toBeEnabled()
  expect(dialog.getByLabelText('起始序号')).toHaveValue(4)
  expect(dialog.getByLabelText('本次数量')).toHaveValue(1)
  expect(dialog.getByText('xbob.02@example.org')).toBeVisible()
  expect(posts()).toHaveLength(1)
})

it('retries an explicit group using the original group key and stops on unsafe continuation', async () => {
  const group = (offset: number, canContinue: boolean) => ({ ...page(50 + offset, offset), canContinue })
  const respond = vi.fn().mockReturnValueOnce(group(0, true)).mockRejectedValueOnce(new TypeError('lost'))
    .mockReturnValueOnce(group(50, false))
  const { user, posts } = openPage(respond)
  const dialog = await openForm(user)
  await user.click(button('文件导入'))
  const names = Array.from({ length: 101 }, (_, i) => 'team' + i)
  await user.upload(dialog.getByLabelText('邮箱名文件'), new File([names.join('\n')], 'boxes.txt'))
  await dialog.findByText('team0@example.org')
  await user.click(button('确认批量创建'))
  expect(await screen.findByText(/已完成的结果已保留/)).toBeVisible()
  await user.click(button('重试当前组'))
  expect(await screen.findByText(/剩余 1 个未提交/)).toBeVisible()
  const sent = posts()
  expect(sent.map(([url]) => url)).toEqual([batchPath, batchPath, batchPath])
  expect(sent[0][1]?.headers).not.toEqual(sent[1][1]?.headers)
  expect(sent[1][1]?.headers).toEqual(sent[2][1]?.headers)
  expect(sent[1][1]?.body).toEqual(sent[2][1]?.body)
  expect(JSON.parse(String(sent[1][1]?.body)).localParts).toEqual(names.slice(50, 100))
})

it('clears a valid selection on a bad file and rejects results for a different name', async () => {
  const { user, posts } = openPage(() => ({ ...success, canContinue: false }))
  const dialog = await openForm(user)
  await user.click(button('文件导入'))
  const file = dialog.getByLabelText('邮箱名文件')
  await user.upload(file, new File(['first'], 'a.txt'))
  await dialog.findByText('first@example.org')
  await user.upload(file, new File(['bad@example.org'], 'b.txt'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('非法字符')
  expect(button('确认批量创建')).toBeDisabled()
  await user.upload(file, new File(['second'], 'c.txt'))
  await dialog.findByText('second@example.org')
  await user.click(button('确认批量创建'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('结果不完整')
  expect(posts()).toHaveLength(1)
})

function page(total: number, offset: number) {
  const created = Math.min(50, total - offset)
  return {
    offset, total, created, failed: 0, nextOffset: offset + created < total ? offset + created : undefined,
    results: Array.from({ length: created }, (_, n) => ({ address: `team${offset + n}@example.org`, password: `credential-${offset + n}` })),
  }
}

function pendingResponse() {
  let finish!: (value: unknown) => void
  const response = new Promise(resolve => { finish = resolve })
  return { response, finish }
}

const advance = (ms = 1500) => act(() => vi.advanceTimersByTimeAsync(ms))

function expectPoll([url, options]: Parameters<typeof fetch>, post: RequestInit | undefined, offset: number) {
  expect(url).toBe(batchPath + '/progress?offset=' + offset)
  expect(options).toMatchObject({ method: 'GET', credentials: 'same-origin', cache: 'no-store', redirect: 'error' })
  expect(options?.body).toBeUndefined()
  expect(options?.headers).toEqual({
    'Idempotency-Key': new Headers(post?.headers).get('Idempotency-Key'),
    'X-MCMS-Session-Key': 'test-session',
  })
}

it('adds live group counts to returned results and excludes paused time from speed and ETA', async () => {
  const first = pendingResponse(), second = pendingResponse(), late = pendingResponse()
  const { user, progress, posts, polls } = openPage(vi.fn().mockReturnValueOnce(first.response).mockReturnValueOnce(second.response))
  progress.mockReturnValueOnce({ processed: 12, created: 11, failed: 1 })
    .mockReturnValueOnce(late.response)
    .mockReturnValueOnce({ processed: 4, created: 3, failed: 1 })
  const dialog = await openForm(user, '60')
  vi.useFakeTimers()
  fireEvent.click(button('确认批量创建'))
  const status = dialog.getByRole('region', { name: '创建进度' })
  const bar = dialog.getByRole('progressbar', { name: '批量创建进度' })
  await advance(1499)
  expect(polls()).toHaveLength(0)
  expect(bar).toHaveValue(0)
  expect(status).toHaveTextContent('预计剩余 计算中')
  fireEvent.click(button('本组完成后暂停'))
  await advance(1)
  expectPoll(polls()[0], posts()[0][1], 0)
  expect(status).toHaveTextContent('本组 12 / 50')
  expect(status).toHaveTextContent('后台已确认 · 成功 11 · 失败 1')
  expect(status).toHaveTextContent('平均速度 8.0 个/秒')
  expect(status).toHaveTextContent('预计剩余 6 秒')
  expect(bar).toHaveValue(12)
  await advance()
  const result = page(60, 0)
  await act(async () => first.finish({
    ...result, created: 49, failed: 1, results: [...result.results.slice(0, 49), { address: '', error: '地址冲突' }],
  }))
  expect(polls()[1][1]?.signal?.aborted).toBe(true)
  expect(status).toHaveTextContent('已暂停 · 已处理 50 / 60')
  await advance(60_000)
  expect(polls()).toHaveLength(2)
  expect(posts()).toHaveLength(1)
  expect(button('导出 JSON')).toBeEnabled()
  fireEvent.click(button('继续创建'))
  expect(status).toHaveTextContent('本组 0 / 10')
  await advance()
  expectPoll(polls()[2], posts()[1][1], 50)
  expect(posts()[1][1]?.headers).toEqual(posts()[0][1]?.headers)
  await act(async () => late.finish({ processed: 50, created: 49, failed: 1 }))
  expect(bar).toHaveValue(54)
  expect(status).toHaveTextContent('本组 4 / 10')
  expect(status).toHaveTextContent('后台已确认 · 成功 52 · 失败 2')
  expect(status).toHaveTextContent('平均速度 12.0 个/秒')
  expect(status).toHaveTextContent('预计剩余 1 秒')
  expect(dialog.getByText(/仅导出本次返回密码的 49 个账号/)).toBeVisible()
  await act(async () => second.finish(page(60, 50)))
  expect(status).toHaveTextContent('已完成 · 已处理 60 / 60')
  expect(dialog.getByText('成功 59')).toBeVisible()
  await advance(5000)
  expect(polls()).toHaveLength(3)
})

it('polls file groups with their own POST keys at offset zero and never sends names or the shared password', async () => {
  const first = pendingResponse(), second = pendingResponse(), retry = pendingResponse(), late = pendingResponse()
  const { user, posts, polls, progress } = openPage(vi.fn()
    .mockReturnValueOnce(first.response).mockReturnValueOnce(second.response).mockReturnValueOnce(retry.response))
  progress.mockReturnValueOnce({ processed: 1, created: 1, failed: 0 })
    .mockReturnValueOnce(late.response).mockReturnValueOnce({ processed: 1, created: 0, failed: 1 })
  const dialog = await openForm(user)
  const names = Array.from({ length: 51 }, (_, i) => 'private' + i)
  const secret = crypto.randomUUID()
  await user.click(button('文件导入'))
  await user.upload(dialog.getByLabelText('邮箱名文件'), new File([names.join('\n')], 'names.txt'))
  await dialog.findByText('private0@example.org')
  await user.click(dialog.getByRole('radio', { name: '统一密码' }))
  change(dialog.getByLabelText('本批统一密码'), secret)
  await user.click(button('显示统一密码'))
  vi.useFakeTimers()
  fireEvent.click(button('确认批量创建'))
  await advance()
  expectPoll(polls()[0], posts()[0][1], 0)
  expect(dialog.queryByDisplayValue(secret)).toBeNull()
  expect(dialog.getByText('private0@example.org')).not.toBeVisible()
  expect(dialog.queryByRole('button', { name: /导出|显示密码/ })).toBeNull()
  await act(async () => first.finish({
    results: names.slice(0, 50).map(name => ({ address: name + '@example.org' })),
    created: 50, failed: 0, passwordMode: 'shared', canContinue: true,
  }))
  await advance()
  expectPoll(polls()[1], posts()[1][1], 0)
  expect(posts()[1][1]?.headers).not.toEqual(posts()[0][1]?.headers)
  await act(async () => second.finish(new Response(null, { status: 503 })))
  expect(polls()[1][1]?.signal?.aborted).toBe(true)
  fireEvent.click(button('重试当前组'))
  await act(async () => late.finish({ processed: 1, created: 1, failed: 0 }))
  expect(dialog.getByText('本组 0 / 1')).toBeVisible()
  await advance()
  expectPoll(polls()[2], posts()[2][1], 0)
  expect(posts()[2][1]?.headers).toEqual(posts()[1][1]?.headers)
  expect(JSON.stringify(polls())).not.toMatch(/private|sharedPassword|localParts/)
  expect(JSON.stringify(polls())).not.toContain(secret)
  expect(dialog.getByText('本组 1 / 1')).toBeVisible()
  expect(dialog.getByText(/后台已确认 · 成功 50 · 失败 1/)).toBeVisible()
  expect(dialog.getByText(/仅导出成功的 50 个账号/)).toBeVisible()
  expect(dialog.queryByText(secret)).toBeNull()
  await act(async () => retry.finish({
    results: [{ address: 'private50@example.org', error: '地址冲突' }],
    created: 0, failed: 1, passwordMode: 'shared', canContinue: false,
  }))
  expect(dialog.getByText('失败 1')).toBeVisible()
})

it('keeps the last trustworthy single-group counts across empty, invalid, regressive and failed polls', async () => {
  const post = pendingResponse()
  const { user, progress, posts } = openPage(() => post.response)
  const dialog = await openForm(user, '10')
  const events = vi.spyOn(window, 'dispatchEvent')
  progress.mockReturnValueOnce({ processed: 3, created: 2, failed: 1 })
  vi.useFakeTimers()
  fireEvent.click(button('确认批量创建'))
  await advance()
  const status = dialog.getByRole('region', { name: '创建进度' })
  for (const value of [
    new Response(null, { status: 204 }), new Response('bad JSON'),
    Response.json({ error: 'private error' }, { status: 401 }),
    Response.json({ code: 'session_changed' }, { status: 409 }),
    { processed: 11, created: 10, failed: 1 }, { processed: 5, created: 2, failed: 2 },
    { processed: 4, created: 2.5, failed: 1.5 }, { processed: 6, created: 7, failed: -1 },
    { processed: 4, created: 1, failed: 3 }, { processed: 4, created: 4, failed: 0 },
    { processed: '5', created: 4, failed: 1 },
  ]) {
    progress.mockReturnValueOnce(value)
    await advance()
    expect(status).toHaveTextContent('本组 3 / 10')
    expect(status).toHaveTextContent('后台已确认 · 成功 2 · 失败 1')
  }
  progress.mockRejectedValueOnce(new TypeError('private error')).mockReturnValueOnce({ processed: 8, created: 7, failed: 1 })
  await advance()
  expect(dialog.queryByRole('alert')).toBeNull()
  expect(status).toHaveTextContent('本组 3 / 10')
  await advance()
  expect(status).toHaveTextContent('本组 8 / 10')
  expect(events.mock.calls.some(([event]) => event.type.startsWith('mcms-session-'))).toBe(false)
  expect(posts()).toHaveLength(1)
  expect(posts()[0][1]?.signal?.aborted).toBe(false)
  await act(async () => post.finish(page(10, 0)))
  expect(dialog.getByText('成功 10')).toBeVisible()
})

it('cancels slow polls independently and stops polling when unmounted', async () => {
  const post = pendingResponse(), slow = pendingResponse()
  const { user, progress, polls, posts, unmount } = openPage(() => post.response)
  progress.mockReturnValue(slow.response)
  await openForm(user)
  vi.useFakeTimers()
  fireEvent.click(button('确认批量创建'))
  await advance(3000)
  expect(polls()[0][1]?.signal?.aborted).toBe(true)
  expect(polls()[1][1]?.signal?.aborted).toBe(false)
  expect(posts()[0][1]?.signal?.aborted).toBe(false)
  unmount()
  expect(polls()[1][1]?.signal?.aborted).toBe(true)
  expect(posts()[0][1]?.signal?.aborted).toBe(true)
  await advance(5000)
  expect(polls()).toHaveLength(2)
  expect(vi.getTimerCount()).toBe(0)
})

it('automatically submits 5000 in sequence, paginates the table and exports every credential', async () => {
  const created = vi.fn((_blob: Blob) => 'blob:export')
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = created
    static revokeObjectURL = vi.fn()
  })
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  let offset = 0
  const { user, posts } = openPage(() => {
    const result = page(5000, offset)
    offset += 50
    return result
  })
  await openForm(user, '5000')
  await user.click(button('确认批量创建'))
  expect(await screen.findByText('成功 5000', {}, { timeout: 8000 })).toBeVisible()
  const sent = posts()
  expect(sent).toHaveLength(100)
  for (const [i, [url, init]] of sent.entries()) {
    expect(url).toBe(batchPath + (i ? '?offset=' + (i * 50) : ''))
    expect(init?.body).toEqual(sent[0][1]?.body)
    expect(init?.headers).toEqual(sent[0][1]?.headers)
  }
  expect(screen.getAllByRole('row')).toHaveLength(51)
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: '下一页' }))
  expect(screen.getByText('team50@example.org')).toBeVisible()
  await user.click(button('导出 JSON'))
  const raw = await new Promise<string>(resolve => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.readAsText(created.mock.calls[0][0])
  })
  const rows = JSON.parse(raw)
  expect(rows).toHaveLength(5000)
  expect(rows[4999]).toMatchObject({ email: 'team4999@example.org', password: 'credential-4999' })
  expect(JSON.stringify([localStorage, sessionStorage])).not.toContain('credential-4999')
}, 12000)

it('pauses between groups and only retries the failed offset with the same key', async () => {
  let finish!: (value: unknown) => void
  const wait = new Promise(resolve => { finish = resolve })
  const respond = vi.fn().mockReturnValueOnce(wait).mockRejectedValueOnce(new TypeError('lost'))
    .mockReturnValueOnce(page(51, 50))
  const { user, posts } = openPage(respond)
  await openForm(user, '51')
  await user.click(button('确认批量创建'))
  await user.click(button('本组完成后暂停'))
  finish(page(51, 0))
  expect(await screen.findByText('成功 50')).toBeVisible()
  expect(posts()).toHaveLength(1)
  await user.click(button('继续创建'))
  expect(await screen.findByText(/已完成的结果已保留/)).toBeVisible()
  expect(button('导出 CSV')).toBeEnabled()
  await user.click(button('重试当前组'))
  expect(await screen.findByText('成功 51')).toBeVisible()
  const sent = posts()
  expect(sent.map(([url]) => url)).toEqual([batchPath, batchPath + '?offset=50', batchPath + '?offset=50'])
  expect(sent[2][1]?.headers).toEqual(sent[1][1]?.headers)
  expect(screen.getByText(/仅导出本次返回密码的 51 个账号/)).toBeVisible()
})

it('does not submit the rest after the server stops or returns an unsafe continuation', async () => {
  const { user, posts } = openPage(vi.fn()
    .mockReturnValueOnce({ ...page(150, 0), nextOffset: 100 })
    .mockReturnValueOnce({ ...page(150, 0), nextOffset: undefined }))
  await openForm(user, '150')
  await user.click(button('确认批量创建'))
  expect(await screen.findByRole('alert')).toHaveTextContent('结果不完整')
  await user.click(button('重试原批次'))
  expect(await screen.findByText(/剩余 100 个未提交/)).toBeVisible()
  expect(posts()).toHaveLength(2)
  expect(screen.queryByRole('button', { name: '继续创建' })).toBeNull()
})

it('never silently switches the filtered domain when it is unavailable', async () => {
  const { user, posts } = openPage(() => success)
  await screen.findByRole('option', { name: /closed.test/ })
  await user.selectOptions(screen.getByLabelText('按域名筛选'), 'closed.test')
  const dialog = await openForm(user)
  expect(dialog.getByLabelText('所属域名')).toHaveValue('')
  expect(dialog.getByRole('alert')).toHaveTextContent('指定域名不可用')
  expect(button('确认批量创建')).toBeDisabled()
  await user.selectOptions(dialog.getByLabelText('所属域名'), 'example.org')
  expect(button('确认批量创建')).toBeEnabled()
  expect(posts()).toHaveLength(0)
})

it('disables batch creation with no authorized domains', () => {
  openPage(() => success, [])
  expect(button('批量创建')).toBeDisabled()
})

it('submits one session-bound batch, displays partial errors, exports once-only credentials and clears on close', async () => {
  const created = vi.fn((_blob: Blob) => 'blob:download')
  const revoked = vi.fn()
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = created
    static revokeObjectURL = revoked
  })
  const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  let resolve!: (value: unknown) => void
  const waiting = new Promise(done => { resolve = done })
  const { user, posts, requests } = openPage(() => waiting)
  const dialog = await openForm(user, '2')
  await user.type(dialog.getByLabelText(/邮箱前缀/), 'team')
  await user.dblClick(button('确认批量创建'))
  await user.keyboard('{Escape}')
  expect(button('正在创建…')).toBeDisabled()
  expect(posts()).toHaveLength(1)
  const [url, options] = posts()[0]
  expect(url).toBe(batchPath)
  expect(options).toMatchObject({
    method: 'POST', credentials: 'same-origin', cache: 'no-store',
    headers: {
      'Content-Type': 'application/json', 'X-MCMS-Session-Key': 'test-session',
      'Idempotency-Key': expect.stringMatching(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i),
    },
  })
  expect(JSON.parse(String(options?.body))).toEqual({ domain: 'example.org', count: 2, prefix: 'team' })
  resolve({
    created: 1, failed: 1, imapHost: 'mx.example.internal', imapPort: 1993,
    results: [account, { address: 'team456@example.org', error: '地址冲突' }],
  })
  expect(await screen.findByText('成功 1')).toBeVisible()
  expect(screen.getByText('失败 1')).toBeVisible()
  expect(screen.getByText(/地址冲突/)).toBeVisible()
  expect(screen.queryByText(account.password)).toBeNull()
  expect(requests.mock.calls.filter(([url]) => url.pathname.endsWith('/domains'))).toHaveLength(2)
  expect(requests.mock.calls.filter(([url]) => url.pathname === '/api/v1/mailboxes')).toHaveLength(2)
  await user.click(button('显示密码'))
  expect(screen.getByText(account.password)).toBeVisible()
  const host = screen.getByLabelText('IMAP 服务器')
  const port = screen.getByLabelText('IMAP 端口')
  expect(host).toHaveValue('mx.example.internal')
  expect(port).toHaveValue('1993')
  expect(screen.getByText(/仅限内网/)).toBeVisible()
  change(host, '=danger')
  expect(button('导出 CSV')).toBeDisabled()
  expect(button('导出 JSON')).toBeDisabled()
  change(host, 'imap.example.org')
  change(port, '65536')
  expect(button('导出 CSV')).toBeDisabled()
  expect(button('导出 JSON')).toBeDisabled()
  change(port, '993')
  expect(created).not.toHaveBeenCalled()
  await user.click(button('导出 JSON'))
  await user.click(button('导出 CSV'))
  expect(click).toHaveBeenCalledTimes(2)
  const files = await Promise.all(created.mock.calls.map(([blob]) => new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.onerror = () => reject(reader.error)
    reader.readAsText(blob)
  })))
  expect(JSON.parse(files[0])).toEqual([{ email: account.address, password: account.password, imap_host: 'imap.example.org', imap_port: 993 }])
  expect(files[1]).toBe('email,password,imap_host,imap_port\r\n"team123@example.org","sample-credential-01","imap.example.org",993\r\n')
  await waitFor(() => expect(revoked).toHaveBeenCalledTimes(2))
  expect(posts()).toHaveLength(1)
  expect(JSON.stringify([localStorage, sessionStorage])).not.toContain(account.password)
  await user.keyboard('{Escape}')
  expect(screen.getByRole('alert')).toHaveTextContent('无法再次导出')
  await user.click(button('返回'))
  expect(host).toHaveValue('imap.example.org')
  await user.click(button('完成'))
  await user.click(button('确认关闭'))
  expect(screen.queryByRole('dialog')).toBeNull()
  await openForm(user)
  expect(screen.queryByText(account.password)).toBeNull()
  expect(screen.queryByLabelText('IMAP 服务器')).toBeNull()
})

it('reuses the same key and body after network failure, handles masked replay, and rotates for a new batch', async () => {
  const respond = vi.fn().mockRejectedValueOnce(new TypeError('network failure'))
    .mockReturnValueOnce({ ...success, results: [{ address: account.address }] })
    .mockReturnValueOnce(success)
  const { user, posts } = openPage(respond)
  const dialog = await openForm(user)
  await user.click(button('确认批量创建'))
  expect(await dialog.findByRole('alert')).toHaveTextContent('原批次')
  expect(dialog.getByLabelText('创建数量')).toBeDisabled()
  await user.click(button('重试原批次'))
  expect(await screen.findByText(/重试不会再次返回密码/)).toBeVisible()
  expect(screen.queryByRole('button', { name: /导出|显示密码/ })).toBeNull()
  await user.click(button('完成'))
  await openForm(user)
  await user.click(button('确认批量创建'))
  expect(await screen.findByText(/未配置 IMAP/)).toHaveTextContent('外部同步前必须填写')
  expect(screen.getByLabelText('IMAP 服务器')).toHaveValue('')
  expect(screen.getByLabelText('IMAP 端口')).toHaveValue('993')
  expect(button('导出 CSV')).toBeEnabled()
  expect(button('导出 JSON')).toBeEnabled()
  const [first, retry, next] = posts().map(([, options]) => options!)
  expect(JSON.parse(String(first.body))).toEqual({ domain: domain.name, count: 1 })
  expect(retry.body).toBe(first.body)
  expect(retry.headers).toEqual(first.headers)
  expect(new Headers(next.headers).get('Idempotency-Key')).not.toBe(new Headers(first.headers).get('Idempotency-Key'))
})

it('shows project errors, refuses incomplete results and keeps unsafe passwords out of CSV', async () => {
  const respond = vi.fn().mockReturnValueOnce(Response.json({ error: '域名未授权' }, { status: 403 }))
    .mockReturnValueOnce({ ...success, results: [] })
    .mockReturnValueOnce({ ...success, results: [{ ...account, password: '=unsafe' }] })
  const { user } = openPage(respond)
  await openForm(user)
  await user.click(button('确认批量创建'))
  expect(await screen.findByRole('alert')).toHaveTextContent('域名未授权')
  await user.click(button('确认批量创建'))
  expect(screen.getByRole('alert')).toHaveTextContent('结果不完整')
  await user.click(button('重试原批次'))
  expect(await screen.findByText(/识别为公式/)).toBeVisible()
  expect(button('导出 CSV')).toBeDisabled()
  expect(button('导出 JSON')).toBeEnabled()
})

it('discards an in-flight result after the active account changes', async () => {
  const post = pendingResponse(), read = pendingResponse()
  const { user, posts, progress, polls } = openPage(() => post.response)
  progress.mockReturnValueOnce(read.response)
  await openForm(user)
  vi.useFakeTimers()
  fireEvent.click(button('确认批量创建'))
  await advance()
  setActiveSessionKey('another-session')
  await act(async () => read.finish({ processed: 1, created: 1, failed: 0 }))
  await advance(5000)
  expect(polls()).toHaveLength(1)
  expect(screen.getByRole('progressbar', { name: '批量创建进度' })).toHaveValue(0)
  await act(async () => post.finish(success))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText(account.address)).toBeNull()
  expect(posts()).toHaveLength(1)
})

it('suppresses credentials on an explicitly flagged replay and presents all-failed batches without export', async () => {
  const respond = vi.fn()
    .mockReturnValueOnce(Response.json(success, { headers: { 'X-Idempotency-Replayed': 'true' } }))
    .mockReturnValueOnce({ created: 0, failed: 1, results: [{ address: '', error: '无法分配地址' }] })
  const { user } = openPage(respond)
  await openForm(user)
  await user.click(button('确认批量创建'))
  expect(await screen.findByText(/重试不会再次返回密码/)).toBeVisible()
  expect(screen.queryByRole('button', { name: /导出|显示密码/ })).toBeNull()
  await user.click(button('完成'))
  await openForm(user)
  await user.click(button('确认批量创建'))
  expect(await screen.findByText(/无法分配地址/)).toBeVisible()
  expect(screen.getByText('成功 0')).toBeVisible()
  expect(screen.queryByRole('button', { name: /导出|显示密码/ })).toBeNull()
  await user.click(button('完成'))
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('lets the user cancel navigation to finish saving one-time credentials', async () => {
  const { router, user } = openPage(() => success)
  await openForm(user)
  await user.click(button('确认批量创建'))
  await screen.findByText('成功 1')
  await act(() => router.navigate('/domains'))
  expect(router.state.location.pathname).toBe('/mailboxes')
  expect(screen.getByRole('alert')).toHaveTextContent('无法再次导出')
  await user.click(button('返回'))
  expect(button('导出 JSON')).toBeEnabled()
  await act(() => router.navigate('/domains'))
  await user.click(button('确认关闭'))
  expect(router.state.location.pathname).toBe('/domains')
  expect(screen.queryByRole('dialog')).toBeNull()
})
