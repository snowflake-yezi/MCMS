import test from 'node:test'
import assert from 'node:assert/strict'
import { api, ApiError } from '../src/api/client.ts'
import { createDraftSubmission, composeBody, replyFields, retryRecipients } from '../src/lib/mailDraft.ts'
import { candidateZones, needsZoneConfirmation, formatZoneRecords, guessRootZone, toRelativeHost } from '../src/lib/dnsZone.ts'

test('only failed destinations populate retry fields, including a Bcc-only retry', () => {
  const message = {
    status: 'partial', to: ['User@example.org'], cc: ['copy@other.org'], bcc: ['user@example.org'],
    deliveries: [
      { recipients: ['User@example.org'], status: 'sent' },
      { recipients: ['copy@other.org'], status: 'unknown' },
      { recipients: ['user@example.org'], status: 'failed' },
    ],
  }
  assert.deepEqual(retryRecipients(message), { to: [], cc: [], bcc: ['user@example.org'] })
  assert.deepEqual(retryRecipients({ ...message, status: 'unknown' }), { to: [], cc: [], bcc: message.bcc })
  assert.equal(retryRecipients({ ...message, retryableRecipients: { to: [], cc: [], bcc: [] } }), undefined)
  assert.equal(retryRecipients({ ...message, status: 'failed', deliveries: [] }), undefined)
})

test('reply target, authorized alias precedence and thread ancestry', () => {
  const mailbox = { address: 'me@example.org', aliases: [{ address: 'alias@example.org', enabled: true }, { address: 'disabled@example.org', enabled: false }] }
  const detail = { deliveredTo: ['ALIAS@example.org'], toAddresses: [mailbox.address], cc: [], replyTo: ['reply@example.org'], references: [], inReplyTo: ['<root>', '<root>'], messageId: '<parent>' }
  assert.deepEqual(replyFields(detail, mailbox, 'sender@example.org'), { fromAddress: 'alias@example.org', to: ['reply@example.org'], inReplyTo: '<parent>', references: '<root> <parent>' })
  const fallback = replyFields({ ...detail, deliveredTo: ['disabled@example.org'], replyTo: [] }, mailbox, 'sender@example.org')
  assert.equal(fallback.fromAddress, mailbox.address)
  assert.deepEqual(fallback.to, ['sender@example.org'])
})

test('compose submits only the active body', () => {
  assert.deepEqual(composeBody(true, 'discarded', '<p>current</p>'), { text: '', html: '<p>current</p>' })
  assert.deepEqual(composeBody(false, 'current', 'discarded'), { text: 'current', html: '' })
})

test('bulk copy respects zone boundaries in both display modes', () => {
  const zone = guessRootZone('app.example.co.nz')
  assert.equal(zone, 'example.co.nz')
  assert.deepEqual(toRelativeHost('app.example.co.nz.', zone), { host: 'app', external: false })
  assert.deepEqual(toRelativeHost(zone, zone), { host: '@', external: false })
  assert.equal(toRelativeHost('mx.notexample.co.nz', zone).external, true)
  const inside = [{ name: zone, type: 'MX', value: '10 mail.shared.test.' }]
  const outside = [{ name: 'mail.shared.test', type: 'A', value: '192.0.2.3' }]
  for (const mode of ['relative', 'fqdn']) {
    const lines = formatZoneRecords(inside, outside, mode, zone).split('\n')
    if (mode === 'relative') assert.equal(lines.shift(), `# 主机记录按托管根域 ${zone} 生成，请确认与 DNS 控制台一致`)
    assert.equal(lines.length, 3)
    assert.equal(lines[0].split('\t')[0], mode === 'relative' ? '@' : zone)
    assert.equal(lines[1], `# 以下记录不属于当前根域 (${zone})，请在对应主机根域中配置`)
    assert.equal(lines[2], 'mail.shared.test\tA\t192.0.2.3')
  }
})

test('relative bulk copy confirms the selected zone for delegated subdomains', () => {
  for (const suffix of ['co.za', 'org.hk', 'com.mx', 'net.au', 'edu.tw', 'com.my']) {
    const domain = `a.mail.example.${suffix}`
    assert.deepEqual(candidateZones(domain), [domain, `mail.example.${suffix}`, `example.${suffix}`])
    assert.equal(needsZoneConfirmation(domain, 'relative'), true)
    assert.equal(needsZoneConfirmation(domain, 'fqdn'), false)
  }
  assert.equal(needsZoneConfirmation('example.org', 'relative'), false)
})

test('DNS row gates the relative host copy but leaves the MX target copy enabled', async () => {
  const { createServer } = await import('vite')
  const { createElement: h } = await import('react')
  const { renderToStaticMarkup } = await import('react-dom/server')
  const { MemoryRouter } = await import('react-router-dom')
  const { QueryClient, QueryClientProvider } = await import('@tanstack/react-query')
  const root = new URL('../', import.meta.url)
  const { fileURLToPath } = await import('node:url')
  const server = await createServer({ root: fileURLToPath(root), configFile: false, esbuild: { jsx: 'automatic' }, server: { middlewareMode: true, hmr: false, watch: null }, optimizeDeps: { noDiscovery: true } })
  try {
    const { DomainsPage } = await server.ssrLoadModule('/src/pages/DomainsPage.tsx')
    const { ToastProvider } = await server.ssrLoadModule('/src/components/ui/Toast.tsx')
    const client = new QueryClient()
    for (const [name, blocked] of [['mail.example.org', true], ['example.org', false]]) {
      client.setQueryData(['domains', 'tester', 'list'], { domains: [{ id: 'd', name, enabled: true }] })
      client.setQueryData(['domains', 'tester', 'd', 'dns'], { records: [{ name, type: 'MX', value: '10 mx.example.org.' }] })
      const html = renderToStaticMarkup(h(QueryClientProvider, { client }, h(MemoryRouter, null, h(ToastProvider, null, h(DomainsPage, { username: 'tester' })))))
      const row = html.match(/<tr[^>]*>(?:(?!<\/tr>)[\s\S])*?mx\.example\.org(?:(?!<\/tr>)[\s\S])*?<\/tr>/)?.[0]
      assert.ok(row)
      const [host, target] = row.match(/<button\b[^>]*>/g)
      assert.equal(host.includes('disabled=""'), blocked)
      assert.equal(host.includes('title="请先确认上方托管根域"'), blocked)
      assert.ok(target && !target.includes('disabled=""'))
    }
    client.clear()
  } finally { await server.close() }
})

test('compose key changes only on a new draft or a correction after validation', () => {
  const draft = createDraftSubmission()
  const original = draft.keyFor('original')
  assert.equal(draft.keyFor('edited'), original)
  draft.validationFailed('edited')
  assert.equal(draft.keyFor('edited'), original)
  draft.validationFailed('edited')
  assert.notEqual(draft.keyFor('corrected'), original)
  assert.notEqual(createDraftSubmission().keyFor('original'), original)
})

test('failed send preserves its pending receipt on ApiError', async t => {
  const message = { id: 'saved', status: 'pending' }
  t.mock.method(globalThis, 'fetch', async () => Response.json({ error: '等待确认', message }, { status: 500 }))
  await assert.rejects(api('/api/v1/messages/send', 'POST', {}), err => {
    assert.ok(err instanceof ApiError)
    assert.equal(err.status, 500)
    assert.deepEqual(err.data.message, message)
    return true
  })
})
