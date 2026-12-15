import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { QuarantinePage } from '../QuarantinePage'

const mailboxId = 'box@example.test'
const mailboxUid = 'mbx_original'
const items = Array.from({ length: 50 }, (_, i) => ({
  mailboxId, mailboxUid, id: String(i), subject: `message ${i}`, from: 'sender@example.test',
  receivedAt: '2026-01-01T00:00:00Z',
}))

it('distinguishes query failure, a clean inbox and a filtered empty result', async () => {
  let offline = true
  mockApi((url) => {
    if (!url.pathname.endsWith('/quarantine')) return { mailboxes: [{ address: mailboxId }] }
    if (offline) return Response.json({ error: 'offline' }, { status: 503 })
    return { items: [], hasMore: false }
  })
  const user = userEvent.setup()
  renderConsole(<QuarantinePage username="admin" />)
  expect(await screen.findByRole('alert')).toHaveTextContent('隔离邮件加载失败')
  expect(screen.queryByText('隔离区非常干净')).toBeNull()
  expect(screen.queryByText('0 封待审核')).toBeNull()
  offline = false
  await user.click(screen.getByRole('button', { name: '刷新' }))
  expect(await screen.findByText('隔离区非常干净')).toBeVisible()
  await user.type(screen.getByRole('searchbox'), 'x')
  expect(await screen.findByText('没有符合筛选条件的隔离邮件')).toBeVisible()
  expect(screen.queryByText('隔离区非常干净')).toBeNull()
  await user.click(screen.getByRole('combobox'))
  await user.click(await screen.findByRole('option', { name: mailboxId }))
  await user.clear(screen.getByRole('searchbox'))
  expect(await screen.findByText('没有符合筛选条件的隔离邮件')).toBeVisible()
})

it('reports a pending index separately from the completed action', async () => {
  mockApi((url, method) => {
    if (method === 'POST') return { released: 1, skipped: 0, failed: 0, indexPending: 1, failedItems: [] }
    return url.pathname.endsWith('/quarantine') ? { items: items.slice(0, 1), hasMore: false } : {}
  })
  const user = userEvent.setup()
  renderConsole(<QuarantinePage username="admin" />)
  await user.click(await screen.findByRole('button', { name: '释放' }))
  expect(await screen.findByText('已释放 1 封')).toBeVisible()
  expect(screen.getByText('1 封邮件的索引待同步')).toBeVisible()
  expect(screen.queryByText(/当前展示前/)).toBeNull()
})

it('limits select-all to 50, submits UIDs and retains only skipped or failed mail for retry', async () => {
  const requests: Record<string, unknown>[] = []
  const calls = mockApi((url, method, body) => {
    if (method === 'GET') return url.pathname.endsWith('/quarantine') ? { items, hasMore: true } : {}
    requests.push(body)
    if (url.pathname.endsWith('/release')) return {
      released: 48, skipped: 1, failed: 1,
      failedItems: ['2', '7'].map(emailId => ({ mailboxId, emailId, reason: '待重试' })),
    }
    return { deleted: 1, skipped: 0, failed: 1, failedItems: [{ mailboxId, emailId: '7', reason: '失败' }] }
  })
  const user = userEvent.setup()
  renderConsole(<QuarantinePage username="admin" />)
  await user.click(await screen.findByRole('button', { name: '全选' }))
  expect(screen.getByText('当前展示前 50 封，处理后可刷新查看后续邮件')).toBeVisible()
  const query = calls.mock.calls.find(([url]) => url.pathname.endsWith('/quarantine'))
  expect(query?.[0].searchParams.get('limit')).toBe('50')
  await user.click(screen.getByRole('button', { name: '批量释放 (50)' }))
  expect(await screen.findByText('已释放 48 封，跳过/失败 2 封')).toBeVisible()
  expect(requests[0]).toEqual({ items: items.map(m => ({ mailboxId, mailboxUid, emailId: m.id })) })
  await user.click(await screen.findByRole('button', { name: '永久销毁 (2)' }))
  await user.click(await screen.findByRole('button', { name: '确认永久销毁' }))
  expect(await screen.findByText('已永久销毁 1 封，跳过/失败 1 封')).toBeVisible()
  expect(requests[1]).toEqual({ items: ['2', '7'].map(emailId => ({ mailboxId, mailboxUid, emailId })) })
  expect(screen.getByRole('button', { name: '选择 message 7', pressed: true })).toBeVisible()
  expect(screen.getByRole('button', { name: '批量释放 (1)' })).toBeVisible()
}, 15000)

it('does not transfer a failed selection to a replacement mailbox', async () => {
  let uid = mailboxUid
  mockApi((url, method) => {
    if (method === 'POST') {
      uid = 'mbx_new'
      return { released: 0, skipped: 1, failed: 0, failedItems: [{ mailboxId, emailId: '0', reason: '身份变更' }] }
    }
    return url.pathname.endsWith('/quarantine') ? { items: [{ ...items[0], mailboxUid: uid, subject: uid }] } : {}
  })
  const user = userEvent.setup()
  renderConsole(<QuarantinePage username="admin" />)
  await user.click(await screen.findByRole('button', { name: '全选' }))
  await user.click(screen.getByRole('button', { name: '批量释放 (1)' }))
  expect(await screen.findByRole('button', { name: '选择 mbx_new', pressed: false })).toBeVisible()
  expect(screen.queryByRole('button', { name: /批量释放/ })).toBeNull()
})

it('includes the selected mailbox identity when opening a quarantined message', async () => {
  mockApi(url => url.pathname.endsWith('/quarantine') ? { items: [items[0]] } : {})
  const { router } = renderConsole(<QuarantinePage username="admin" />, '/quarantine')
  await userEvent.click(await screen.findByTitle('在收件箱阅读全文'))
  expect(Object.fromEntries(new URLSearchParams(router.state.location.search))).toEqual({ mailbox: mailboxId, mailboxUid, message: '0', folder: 'junk' })
})
