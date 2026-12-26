import { catalog, endpointCurl, shQuote } from '../../components/integrations/openApiCatalog'
import { examples } from '../../components/integrations/openApiExamples'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { IntegrationsPage } from '../IntegrationsPage'

const host = 'mx.tenant.test'
async function openDocs(published = true) {
  const request = mockApi(url => {
    switch (url.pathname) {
      case '/api/v1/mailboxes': return { mxHost: 'other.test', connection: published ? { imap: { host, port: 1993 } } : undefined }
      case '/api/v1/admin/domains': return { domains: [{ name: 'tenant.test' }] }
      default: return {}
    }
  })
  const user = userEvent.setup()
  renderConsole(<IntegrationsPage username="owner" />)
  expect(request.mock.calls.some(([url]) => url.pathname.endsWith('/mailboxes'))).toBe(false)
  await user.click(screen.getByRole('button', { name: '开发者文档与示例' }))
  expect(await screen.findByText(published ? `IMAP: ${host}:1993 (SSL/TLS)` : /未发布公网 IMAP 入口/, {}, { timeout: 5000 })).toBeVisible()
  return user
}

function operations() {
  return screen.queryAllByRole('button', { name: /^(GET|POST|PATCH|PUT|DELETE) \/open\/v1\// }).map(button => {
    const [method, path] = button.textContent!.match(/^(GET|POST|PATCH|PUT|DELETE)(\/open\/v1\/[^ ]+?)(?=任意|domains:|mailboxes:|messages:)/)!.slice(1)
    return method + ' ' + path.slice('/open/v1'.length)
  })
}

it('exposes every Open API method and path and downloads the spec through the admin session', async () => {
  await openDocs()
  expect(operations()).toEqual([
    'GET /health', 'GET /openapi.yaml', 'GET /domains', 'POST /domains', 'GET /domains/{id}/dns',
    'GET /mailboxes', 'POST /mailboxes', 'POST /mailboxes/batch', 'POST /mailboxes/direct', 'PATCH /mailboxes/{address}/settings', 'PATCH /mailboxes/{address}/password',
    'PUT /mailboxes/{address}/aliases', 'DELETE /mailboxes/{address}', 'GET /messages', 'GET /messages/{mailbox}/{id}',
    'GET /messages/{mailbox}/{id}/raw', 'GET /messages/{mailbox}/{id}/attachments/{part}', 'GET /sync/messages',
    'GET /export/messages', 'POST /messages/send', 'GET /sent', 'GET /sent/{id}',
  ])
  expect(screen.getByRole('link', { name: /下载 OpenAPI/ })).toHaveAttribute('href', '/api/v1/admin/openapi.yaml?download=1')
})

it('intersects categories with path, parameter and JSON field matches', async () => {
  const user = await openDocs()
  const input = screen.getByRole('searchbox', { name: '搜索接口' })
  await user.click(screen.getByRole('button', { name: '邮件搜索、同步与导出 (6)' }))
  expect(operations()).toHaveLength(6)
  await user.type(input, 'messageId')
  expect(operations()).toEqual(['GET /messages', 'GET /messages/{mailbox}/{id}', 'GET /sync/messages', 'GET /export/messages'])
  await user.clear(input)
  await user.type(input, 'raw')
  expect(operations()).toEqual(['GET /messages/{mailbox}/{id}/raw'])
  await user.clear(input)
  await user.click(screen.getByRole('button', { name: '邮箱管理 (8)' }))
  await user.type(input, 'quotaBytes')
  expect(operations()).toEqual(['GET /mailboxes', 'POST /mailboxes', 'POST /mailboxes/direct', 'PATCH /mailboxes/{address}/settings'])
})

it('opens a keyboard-accessible endpoint, copies its command and removes collapsed details', async () => {
  const user = await openDocs()
  const row = screen.getByRole('button', { name: /^POST \/open\/v1\/mailboxes /, expanded: false })
  row.focus()
  await user.keyboard('{Enter}')
  expect(row).toHaveAttribute('aria-expanded', 'true')
  const params = screen.getByRole('table', { name: /路径与查询参数/ })
  expect(within(params).getByRole('row', { name: /Idempotency-Key header string 否/ })).toBeVisible()
  expect(screen.getByText('请求体 JSON 示例').closest('figure')).toHaveTextContent('"quotaBytes": 1073741824')
  expect(screen.getByText('响应 JSON 示例（字段节选）').closest('figure')).toHaveTextContent('passwordOnlyReturnedOnce')
  await user.click(screen.getByRole('button', { name: '复制cURL 命令' }))
  const copied = await navigator.clipboard.readText()
  expect(copied).toContain(`${window.location.origin}/open/v1/mailboxes`)
  expect(copied).toContain('"domain":"tenant.test"')
  await user.click(row)
  expect(row).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByRole('table', { name: /路径与查询参数/ })).toBeNull()
  expect(screen.queryByRole('button', { name: '复制cURL 命令' })).toBeNull()
})

it('switches from cURL to live-host Python IMAP export and Node.js API export', async () => {
  const user = await openDocs()
  expect(screen.getByText('cURL 接入示例').closest('figure')).toHaveTextContent('--data-urlencode')
  await user.click(screen.getByRole('button', { name: /^Python/ }))
  const python = screen.getByText('Python 接入示例').closest('figure')
  expect(python).toHaveTextContent("IMAP4_SSL(imap['host'], imap['port']")
  expect(python).toHaveTextContent("uid('SEARCH', None, 'HEADER', 'Message-ID', msg_id)")
  expect(python).toHaveTextContent('BODY.PEEK[]')
  expect(python).toHaveTextContent('verify_webhook')
  await user.click(screen.getByRole('button', { name: 'Node.js' }))
  const node = screen.getByText('Node.js 接入示例').closest('figure')
  expect(node).toHaveTextContent('crypto.timingSafeEqual')
  expect(node).toHaveTextContent("'/raw'")
  expect(screen.queryByText('Python 接入示例')).toBeNull()
})

it('displays unpublished IMAP and discovers it before using a password', async () => {
  const user = await openDocs(false)
  await user.click(screen.getByRole('button', { name: /^Python/ }))
  const python = screen.getByText('Python 接入示例').closest('figure')
  expect(python).toHaveTextContent("json.loads(read('/health')).get('connection', {}).get('imap')")
  expect(python).toHaveTextContent("if raw is None: raw = read('/messages/{}/{}/raw'")
})

it('quotes dynamic shell arguments and encodes Python and Node string literals', () => {
  const input = "tenant'\\a\nb"
  expect(shQuote(input)).toBe("'tenant'\\''\\a\nb'")
  const endpoint = catalog(input, '').find(e => e.method === 'POST' && e.path === '/mailboxes')!
  const command = endpointCurl(endpoint, input, input)
  expect(command).toContain(shQuote(input + '/mailboxes'))
  expect(command).toContain(shQuote(JSON.stringify(endpoint.body)))
  const snippets = examples(input, input)
  expect(snippets.cURL).toContain('base=' + shQuote(input))
  expect(snippets.Python).toContain('Request(' + JSON.stringify(input))
  expect(snippets['Node.js']).toContain('fetch(' + JSON.stringify(input))
})

it('uses sync checkpoints from the indexed feed and zero for live detail', () => {
  const endpoints = catalog('example.org', '')
  expect(endpoints.find(e => e.path === '/messages/{mailbox}/{id}')?.response).toMatchObject({ syncSeq: 0 })
  expect(endpoints.find(e => e.path === '/sync/messages')?.response).toMatchObject({ nextCursor: 37, items: [{ syncSeq: 37 }] })
})

it('shows a retryable API key error before the empty state', async () => {
  let offline = true
  mockApi(url => offline && url.pathname.endsWith('/api-keys')
    ? Response.json({ error: '密钥读取失败' }, { status: 503 }) : { keys: [], domains: [], webhooks: [] })
  renderConsole(<IntegrationsPage username="owner" />)
  expect(await screen.findByRole('alert')).toHaveTextContent('密钥读取失败')
  expect(screen.queryByText('尚未签发第三方 API 密钥')).toBeNull()
  offline = false
  await userEvent.click(screen.getByText('重试'))
  expect(await screen.findByText('尚未签发第三方 API 密钥')).toBeVisible()
})
