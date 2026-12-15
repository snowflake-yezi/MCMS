import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { LogsPage } from '../LogsPage'

it.each([[true, '暂无审计日志记录'], [false, '暂无投递流水']] as const)('retries the failed log query (superAdmin=%s)', async (superAdmin, empty) => {
  let offline = true
  mockApi(url => offline && url.pathname.includes('/logs/')
    ? Response.json({ error: '日志读取失败' }, { status: 503 }) : { entries: [], domains: [] })
  renderConsole(<LogsPage username="owner" superAdmin={superAdmin} />)
  expect(await screen.findByRole('alert')).toHaveTextContent('日志读取失败')
  expect(screen.queryByText(empty)).toBeNull()
  offline = false
  await userEvent.click(screen.getByText('重试'))
  expect(await screen.findByText(empty)).toBeVisible()
})

it('keeps accumulated delivery rows and retries only the failed cursor', async () => {
  const cursors: (string | null)[] = []
  let offline = true
  mockApi(url => {
    if (url.pathname.endsWith('/domains')) return { domains: [] }
    const cursor = url.searchParams.get('cursor')
    cursors.push(cursor)
    if (cursor === 'third' && offline) return Response.json({ error: '下一页读取失败' }, { status: 503 })
    const id = cursor ?? 'first'
    return { entries: [{ id, subject: `Delivery ${id}`, mailbox: 'me@example.org', direction: 'outbound',
      from: 'me@example.org', timestamp: '2026-01-01T00:00:00Z', status: 'sent' }],
      hasMore: id !== 'third', nextCursor: id === 'first' ? 'second' : 'third' }
  })
  renderConsole(<LogsPage username="owner" superAdmin={false} />)
  await userEvent.click(await screen.findByText('加载更多'))
  await screen.findByText('Delivery second')
  await userEvent.click(screen.getByText('加载更多'))
  expect(await screen.findByRole('alert')).toHaveTextContent('下一页读取失败')
  expect(screen.getByText('Delivery first')).toBeVisible()
  expect(screen.getByText('Delivery second')).toBeVisible()
  offline = false
  await userEvent.click(screen.getByText('重试'))
  expect(await screen.findByText('Delivery third')).toBeVisible()
  expect(screen.getAllByText(/^Delivery /)).toHaveLength(3)
  expect(screen.queryByRole('alert')).toBeNull()
  expect(cursors).toEqual([null, 'second', 'third', 'third'])
})
