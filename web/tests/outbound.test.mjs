import test from 'node:test'
import assert from 'node:assert/strict'
import { api, ApiError } from '../src/api/client.ts'
import { localDayBound, hasRemoteImages, replyAllFields, createDraftSubmission, composeBody, replyFields, retryRecipients } from '../src/lib/mailDraft.ts'
import { candidateZones, formatZoneRecords, guessRootZone, toRelativeHost } from '../src/lib/dnsZone.ts'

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

test('candidate zones run from the delegated subdomain to the root zone', () => {
  assert.deepEqual(candidateZones('example.org'), ['example.org'])
  assert.deepEqual(candidateZones('mail.example.org'), ['mail.example.org', 'example.org'])
  for (const suffix of ['co.za', 'org.hk', 'com.mx', 'net.au', 'edu.tw', 'com.my']) {
    const domain = `a.mail.example.${suffix}`
    assert.deepEqual(candidateZones(domain), [domain, `mail.example.${suffix}`, `example.${suffix}`])
  }
})

test('DNS allows immediate relative host, MX target and bulk copy under example.org', async () => {
  const { JSDOM } = await import('jsdom')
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
    for (const [name, host] of [['mail.example.org', 'mail'], ['example.org', '@']]) {
      client.setQueryData(['domains', 'tester', 'list'], { domains: [{ id: 'd', name, enabled: true }] })
      client.setQueryData(['domains', 'tester', 'd', 'dns'], { records: [{ name, type: 'MX', value: '10 mx.example.org.' }] })
      const html = renderToStaticMarkup(h(QueryClientProvider, { client }, h(MemoryRouter, null, h(ToastProvider, null, h(DomainsPage, { username: 'tester' })))))
      const page = JSDOM.fragment(html)
      assert.equal(page.querySelector('input[type="checkbox"]'), null)
      assert.equal(page.querySelector('button[aria-pressed="true"]').textContent, 'example.org')
      const row = page.querySelector('tbody tr')
      assert.equal(row.querySelector('code span').textContent, host)
      assert.equal(row.querySelector(`button[aria-label="复制主机记录 ${host}"]`).disabled, false)
      assert.equal(row.querySelector('button[aria-label="复制 MX 记录值"]').disabled, false)
      assert.equal(row.cells[3].querySelector('code').textContent, 'mx.example.org')
      assert.equal([...page.querySelectorAll('button')].find(button => button.textContent === '复制全部').disabled, false)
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

test('reply-all excludes mailbox identities and deduplicates domains across To and Cc', () => {
  const box = { address: 'me@example.org', aliases: [{ address: 'alias@example.org', enabled: true }] }
  const detail = { deliveredTo: [box.aliases[0].address], replyTo: ['Joe@Example.org', 'Joe@example.org'], toAddresses: [box.address, 'extra@example.org'], cc: ['joe@example.org', 'Joe@example.org', 'alias@EXAMPLE.ORG', 'extra@EXAMPLE.ORG'], references: ['root'], messageId: 'parent' }
  assert.deepEqual(replyAllFields(detail, box, 'ignored@example.org'), { fromAddress: 'alias@example.org', to: ['Joe@Example.org'], cc: ['extra@example.org', 'joe@example.org'], inReplyTo: 'parent', references: 'root parent' })
})

test('remote image detection distinguishes network images from links and local images', () => {
  for (const html of ['<IMG alt="logo" SRC="HTTPS://img.test/a">', "<img src='http://img.test/pixel'>", '<img src=https://img.test/a>']) assert.equal(hasRemoteImages(html), true)
  for (const html of ['<a href="https://img.test">link</a>', '<img src="data:image/png;base64,A">', '<img src="cid:logo">']) assert.equal(hasRemoteImages(html), false)
})

test('calendar filters use local midnights across a DST change', () => {
  const old = process.env.TZ
  try {
    process.env.TZ = 'America/New_York'
    assert.equal(localDayBound('2026-03-08'), '2026-03-08T05:00:00.000Z')
    assert.equal(localDayBound('2026-03-08', true), '2026-03-09T04:00:00.000Z')
    assert.equal(localDayBound(''), '')
  } finally { if (old === undefined) delete process.env.TZ; else process.env.TZ = old }
})

test('remote image sources are detected in inert markup and the Node fallback', async () => {
  const { JSDOM, ResourceLoader } = await import('jsdom')
  const requests = []
  class Resources extends ResourceLoader { fetch(url) { requests.push(url); return null } }
  const dom = new JSDOM('', { resources: new Resources() })
  try {
    for (const parser of [undefined, dom.window.DOMParser]) {
      globalThis.DOMParser = parser
      for (const html of ['<img src=//cdn.example/a.png>', '<picture><source srcset="cid:1 1x, https://cdn.example/2.png 2x"></picture>', '<source src="//example.org/a">', '<input type=image src="//example.org/pixel">', '<video poster="//example.org/poster">', '<body background="//example.org/bg">', '<body><table background="https://example.org/bg">', '<div style="background-image:url(//cdn.example/bg.png)">', '<style>.a{background:url("https://example.org/a")}</style>']) assert.equal(hasRemoteImages(html), true, html)
    }
    assert.deepEqual(requests, [])
  } finally { delete globalThis.DOMParser; dom.window.close() }
})

// Exercise the production components, query cache and router against scripted HTTP responses.
test('webmail session, draft and send lifecycle', async t => {
  const { JSDOM } = await import('jsdom')
  const dom = new JSDOM('<main></main>', { url: 'http://localhost/mail' })
  Object.assign(globalThis, { window: dom.window, document: dom.window.document, IS_REACT_ACT_ENVIRONMENT: true })
  const { createElement: h, act } = await import('react')
  const { createRoot } = await import('react-dom/client')
  const { createMemoryRouter, RouterProvider, useLocation } = await import('react-router-dom')
  const { QueryClient, QueryClientProvider } = await import('@tanstack/react-query')
  const { createServer } = await import('vite')
  const { fileURLToPath } = await import('node:url')
  const server = await createServer({ root:fileURLToPath(new URL('../',import.meta.url)), configFile:false, esbuild:{jsx:'automatic'}, server:{middlewareMode:true,hmr:false,watch:null}, optimizeDeps:{noDiscovery:true} })
  try {
    const { ComposeDrawer } = await server.ssrLoadModule('/src/components/ComposeDrawer.tsx')
    const { ToastProvider } = await server.ssrLoadModule('/src/components/ui/Toast.tsx')
    const { ThemeProvider } = await server.ssrLoadModule('/src/lib/theme.tsx')
    const { App } = await server.ssrLoadModule('/src/App.tsx')
    const box = 'me@example.org'
    const loaded = {id:'row', revision:4, clientKey:'used-key', fromMailbox:box, to:['to@example.net'], subject:'edited content'}
    const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
    const button = text => [...document.querySelectorAll('button')].find(e => e.textContent === text)
    const click = async el => { assert.ok(el); assert.equal(el.disabled,false); await act(async () => { el.click(); await sleep(10) }) }
    const settle = ms => act(() => sleep(ms))
    function Location() { return h('output', {}, useLocation().pathname) }
    async function mount(t, handler, element, seed) {
      const root = createRoot(document.querySelector('main'))
      const cache = new QueryClient({defaultOptions:{queries:{retry:false,staleTime:Infinity,gcTime:Infinity}}})
      seed?.(cache)
      const calls = []
      t.mock.method(globalThis,'fetch',async (path, options) => {
        const call = {path, sessionKey:options.headers?.['X-MCMS-Session-Key'], method:options.method || 'GET', body:options.body && JSON.parse(options.body)}
        calls.push(call)
        return handler(call)
      })
      t.after(async () => {await act(async () => root.unmount()); cache.clear()})
      const router = createMemoryRouter([{path:'/*',element:h(ThemeProvider,null,h(ToastProvider,null,element,h(Location)))}], {initialEntries:['/overview','/mail']})
      t.after(() => router.dispose())
      await act(async () => root.render(h(QueryClientProvider,{client:cache},h(RouterProvider,{router}))))
      await settle(20)
      // A cold lazy route can still be loading after the initial query settles.
      const deadline = Date.now() + 5000
      while (document.querySelector('[role="status"]')?.textContent.includes('正在加载页面')) {
        assert.ok(Date.now() < deadline, 'route did not finish loading')
        await settle(10)
      }
      return {cache,calls,router}
    }
    const compose = (draft, close, sessionKey = '') => h(ComposeDrawer,{open:true,sessionKey,initialDraft:draft,isAdmin:true,username:'p:s',mailboxes:[{id:box,address:box,mailboxUid:'original-uid'}],onClose:close})
    const cap = available => Response.json({routes:{'example.org':{available}}})
    await t.test('an unchanged draft sends its opening revision and pauses on a stale send', async t => {
      let closed = false
      const {calls} = await mount(t, ({path}) => path.endsWith('capabilities') ? cap(true)
        : Response.json({code:'draft_conflict', error:'草稿已在其他窗口更新或删除，请先刷新确认后再发送'}, {status:409}),
        compose(loaded, () => { closed = true }))
      await click(button('发送'))
      assert.deepEqual(calls.map(c => c.path).slice(1), ['/api/v1/messages/send'])
      assert.equal(calls.at(-1).body.draftId, loaded.id)
      assert.equal(calls.at(-1).body.draftRevision, loaded.revision)
      assert.equal(button('发送').disabled, true)
      assert.ok(button('重新载入最新草稿'))
      assert.equal(button('作为新邮件重新发送'), undefined)
      assert.equal(closed, false)
    })
    await t.test('replayed create never adopts another window’s revision for discard', async t => {
      let attempts = 0, closed = false
      const {calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'DELETE') return Response.json({error:'草稿已在其他窗口更新'}, {status:409})
        if (++attempts === 1) throw new Error('response lost')
        return Response.json({id:'saved', revision:2})
      }, compose({text:'pending'}, () => { closed = true }))
      await click(button('关闭'))
      await click(button('关闭'))
      assert.equal(button('发送').disabled, true)
      await click(button('丢弃草稿'))
      assert.equal(calls.at(-1).path, '/api/v1/drafts/saved?revision=1')
      assert.equal(closed, false)
      await click(button('放弃本地修改'))
      assert.equal(closed, true)
    })
    await t.test('409 retains the edited draft until an explicit key rotation is saved and submitted',async t => {
      let closed=0
      const {calls} = await mount(t, ({path,method,body}) => {
        if(path.endsWith('capabilities')) return cap(true)
        if(path.endsWith('/send')) return body.clientKey === 'used-key' ? Response.json({error:'该发信草稿已提交过，原记录已删除，请新建草稿后再发'},{status:409}) : Response.json({message:{status:'sent'}})
        if(method==='PUT') return Response.json({id:'row',revision:5})
        return Response.json({ok:true})
      },compose(loaded,()=>closed++))
      await settle(1550)
      assert.deepEqual(calls.map(c=>c.method),['GET'])
      await click(button('发送'))
      assert.equal(closed,0)
      assert.equal(button('发送').disabled,true)
      assert.ok(document.body.textContent.includes('当前草稿已保留'))
      assert.equal(calls.some(c=>c.method==='DELETE'),false)
      await click(button('作为新邮件重新发送'))
      const put=calls.at(-1)
      assert.equal(put.body.mailboxUid,'original-uid')
      assert.equal(put.method,'PUT'); assert.equal(put.body.revision,4); assert.notEqual(put.body.clientKey,'used-key')
      await click(button('发送'))
      assert.equal(calls.at(-2).body.clientKey,put.body.clientKey)
      assert.equal(calls.at(-2).body.mailboxUid,put.body.mailboxUid)
      assert.equal(calls.at(-1).path,'/api/v1/drafts/row?revision=5'); assert.equal(closed,1)
    })
    await t.test('relay navigation flushes immediately and replays a lost draft create with the same key',async t=>{
      let attempts=0, closed=0
      const {calls}=await mount(t,({path})=>{
        if(path.endsWith('capabilities'))return cap(false)
        if(++attempts===1)throw new Error('lost response')
        return Response.json({id:'saved',revision:1})
      },compose({subject:'pending'},()=>closed++))
      await click(button('前往配置发信中继'));assert.equal(closed,0);assert.equal(document.querySelector('output').textContent,'/mail')
      await click(button('前往配置发信中继'));assert.equal(closed,1);assert.equal(document.querySelector('output').textContent,'/relays')
      const posts=calls.filter(c=>c.method==='POST');assert.equal(posts.length,2);assert.ok(posts[0].body.createKey);assert.deepEqual(posts[0].body,posts[1].body)
      assert.equal(posts[0].body.mailboxUid,'original-uid')
    })
    await t.test('discard conflicts keep local state and allow reloading the latest version',async t=>{
      let closed=0
      const {calls}=await mount(t,({method,path})=>{
        if(path.endsWith('capabilities'))return cap(true)
        if(method==='DELETE')return Response.json({error:'conflict'},{status:409})
        return Response.json({...loaded,mailboxId:box,revision:5,subject:'newer in another tab'})
      },compose(loaded,()=>closed++))
      await click(button('丢弃草稿'));assert.equal(closed,0);assert.equal(calls.at(-1).path,'/api/v1/drafts/row?revision=4')
      assert.equal(button('发送').disabled,true);await click(button('重新载入最新草稿'))
      assert.equal(document.querySelector('[placeholder="邮件主题"]').value,'newer in another tab');assert.equal(button('发送').disabled,false)
    })
    async function editBody(value) {
      const input = document.querySelector('textarea')
      await act(async () => {
        Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype,'value').set.call(input,value)
        input.dispatchEvent(new window.Event('input',{bubbles:true}))
      })
    }
    await t.test('a lost create followed by a disabled alias rejection reconciles the corrected sender and body', async t => {
      let attempts = 0, closed = false
      const alias = 'disabled@example.org'
      const {calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'PUT') return Response.json({id:'saved', revision:2})
        if (++attempts === 1) throw new Error('response lost')
        if (attempts === 2) return Response.json({error:'alias disabled'}, {status:403})
        return Response.json({id:'saved', revision:1, fromAddress:alias, text:'original'})
      }, compose({fromAddress:alias, text:'original'}, () => { closed = true }))
      await click(button('关闭'))
      await click(button('关闭'))
      assert.equal(closed, false)
      await act(async () => {
        const sender = document.querySelector('select')
        sender.value = box
        sender.dispatchEvent(new window.Event('change', {bubbles:true}))
      })
      await editBody('corrected')
      await click(button('关闭'))
      const writes = calls.filter(c => c.method !== 'GET')
      assert.deepEqual(writes.map(c => c.method), ['POST','POST','POST','PUT'])
      assert.ok(writes[0].body.createKey)
      assert.deepEqual(writes[0].body, writes[1].body)
      assert.equal(writes[2].body.createKey, writes[0].body.createKey)
      assert.equal(writes[3].path, '/api/v1/drafts/saved')
      assert.equal(writes[3].body.revision, 1)
      assert.equal(writes[3].body.fromAddress, box)
      assert.equal(writes[3].body.text, 'corrected')
      assert.equal(closed, true)
    })
    await t.test('corrected body replaces a definitively rejected first create', async t => {
      let closed = false
      const {calls} = await mount(t, ({path,body}) => path.endsWith('capabilities') ? cap(true)
        : body.text === 'short' ? Response.json({id:'saved',revision:1}) : Response.json({code:'payload_too_large', error:'too large'},{status:413}),
        compose({text:'oversized'}, () => { closed = true }))
      await click(button('关闭'))
      assert.equal(closed,false)
      await editBody('short')
      await click(button('关闭'))
      assert.equal(closed,true)
      assert.deepEqual(calls.filter(c=>c.method==='POST').map(c=>c.body.text),['oversized','short'])
    })
    await t.test('ambiguous create is discarded by createKey and failed cleanup can be retried', async t => {
      let closed = false, deletes = 0
      const {calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'POST') throw new Error('response lost')
        return ++deletes === 1 ? Response.json({error:'offline'},{status:503}) : Response.json({ok:true})
      }, compose({text:'pending'},()=>{ closed = true }))
      await click(button('关闭'))
      await click(button('丢弃草稿'))
      assert.equal(closed,false)
      await click(button('丢弃草稿'))
      assert.equal(closed,true)
      const key = calls.find(c=>c.method==='POST').body.createKey
      assert.ok(key)
      assert.deepEqual(calls.filter(c=>c.method==='DELETE').map(c=>c.path),Array(2).fill(`/api/v1/drafts?createKey=${key}`))
    })
    await t.test('ambiguous create discard conflict pauses edits and offers local-only dismissal', async t => {
      let closed = false
      const {calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'POST') throw new Error('response lost')
        return Response.json({error:'conflict'}, {status:409})
      }, compose({text:'pending'},()=>{ closed = true }))
      await click(button('关闭'))
      await click(button('丢弃草稿'))
      assert.equal(closed,false)
      assert.equal(document.querySelector('textarea').value,'pending')
      assert.equal(button('发送').disabled,true)
      await settle(1550)
      await click(button('放弃本地修改'))
      assert.equal(closed,true)
      assert.deepEqual(calls.map(c=>c.method),['GET','POST','DELETE'])
    })
    await t.test('PUT 404 preserves edits for a new draft and DELETE 404 completes discard', async t => {
      let closed = false
      const {calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'POST') return Response.json({id:'replacement',revision:1})
        return Response.json({error:'missing'},{status:404})
      },compose(loaded,()=>{closed=true}))
      await editBody('local edits')
      await click(button('关闭'))
      assert.equal(closed,false)
      assert.ok(document.body.textContent.includes('该草稿已在其他窗口删除'))
      await click(button('保存为新草稿'))
      assert.equal(calls.at(-1).method,'POST')
      assert.equal(calls.at(-1).body.text,'local edits')
      assert.notEqual(calls.at(-1).body.clientKey,loaded.clientKey)
      await click(button('丢弃草稿'))
      assert.equal(closed,true)
      assert.equal(calls.at(-1).path,'/api/v1/drafts/replacement?revision=1')
    })
    for (const target of ['/logs',-1]) {
      await t.test(`navigation ${target} stays on save failure and proceeds on success`, async t => {
        let fail = true, closed = false
        const {router,calls} = await mount(t, ({path}) => path.endsWith('capabilities') ? cap(true)
          : fail ? Response.json({error:'rejected'},{status:400}) : Response.json({id:'saved',revision:1}), compose({},()=>{closed=true}))
        await editBody('latest edit')
        await act(async () => { await router.navigate(target); await sleep(20) })
        assert.equal(router.state.location.pathname,'/mail')
        assert.equal(closed,false)
        assert.equal(document.querySelector('textarea').value,'latest edit')
        fail = false
        await act(async () => { await router.navigate(target); await sleep(20) })
        assert.equal(router.state.location.pathname,target===-1?'/overview':'/logs')
        assert.equal(closed,true)
        assert.deepEqual(calls.filter(c=>c.method==='POST').map(c=>c.body.text),['latest edit','latest edit'])
      })
    }
    await t.test('discard during a blocked navigation waits for create and delete', async t => {
      let finish, closed = false
      const {router,calls} = await mount(t, ({method,path}) => {
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'POST') return new Promise(resolve=>{finish=()=>resolve(Response.json({id:'saved',revision:1}))})
        return Response.json({ok:true})
      },compose({text:'unsaved'},()=>{closed=true}))
      await act(async () => { await router.navigate('/logs') })
      await click(button('丢弃草稿'))
      assert.equal(closed,false)
      await act(async () => { finish(); await sleep(20) })
      assert.equal(router.state.location.pathname,'/logs')
      assert.equal(calls.at(-1).path,'/api/v1/drafts/saved?revision=1')
      assert.equal(closed,true)
    })
    await t.test('queued Compose write aborts locally when the active session key has changed', async t => {
      const {setActiveSessionKey} = await server.ssrLoadModule('/src/api/client.ts')
      setActiveSessionKey('first')
      try {
        const {calls} = await mount(t, () => cap(true), compose({text:'private'},()=>{},'first'))
        setActiveSessionKey('second')
        await settle(1550)
        assert.equal(calls.some(c=>c.method==='POST'),false)
        assert.ok(document.body.textContent.includes('登录会话已变更'))
      } finally { setActiveSessionKey('') }
    })
    await t.test('failed focus refresh preserves the mounted Compose editor and its autosave', async t => {
      const user = {name:'A', principalKey:'a', sessionKey:'first', admin:false}
      let offline = false
      const {cache,calls} = await mount(t, ({path,method}) => {
        if (path.endsWith('/session')) {
          if (offline) throw new Error('network offline')
          return Response.json({user,configured:true})
        }
        if (new URL(path, 'http://localhost').pathname === '/api/v1/mailboxes') return Response.json({mailboxes:[{id:box,address:box}]})
        if (path.endsWith('capabilities')) return cap(true)
        if (method === 'POST') return Response.json({id:'saved',revision:1})
        return Response.json({items:[],total:0,count:0})
      }, h(App), cache=>cache.setQueryData(['session'],{user,configured:true}))
      await click(button('写邮件'))
      const editor = document.querySelector('textarea')
      await editBody('pending on focus')
      offline = true
      await act(async () => { window.dispatchEvent(new window.Event('focus')); await sleep(30) })
      assert.equal(cache.getQueryState(['session']).status, 'error')
      assert.equal(document.querySelector('textarea'), editor)
      assert.equal(editor.value, 'pending on focus')
      await settle(1550)
      assert.deepEqual(calls.filter(c=>c.method==='POST').map(c=>[c.sessionKey,c.body.text]), [['first','pending on focus']])
    })
    for (const notification of ['broadcast','storage','focus','mismatch']) {
      await t.test(`cross-tab account swap with a pending edit: ${notification}`, async t => {
        const first = {name:'A',principalKey:'a',sessionKey:'first',admin:false}
        const second = {name:'B',principalKey:'b',sessionKey:'second',admin:false}
        if (notification === 'broadcast') Object.defineProperty(window,'BroadcastChannel',{configurable:true,value:BroadcastChannel})
        let active = first
        const {cache,calls} = await mount(t, ({path,method,sessionKey}) => {
          if (path.endsWith('/session')) return Response.json({user:active,configured:true})
          if (new URL(path, 'http://localhost').pathname === '/api/v1/mailboxes') return Response.json({mailboxes:[{id:box,address:box}]})
          if (path.endsWith('capabilities')) return cap(true)
          if (method === 'POST') {
            assert.equal(sessionKey,first.sessionKey)
            return Response.json({code:'session_changed'},{status:409})
          }
          return Response.json({items:[],total:0,count:0})
        }, h(App), cache=>cache.setQueryData(['session'],{user:first,configured:true}))
        await click(button('写邮件'))
        await editBody('private edit from A')
        cache.setQueryData(['private-canary'],'secret')
        active = second
        if (notification !== 'mismatch') await act(async () => {
          if (notification === 'broadcast') {
            const tabB = new BroadcastChannel('mcms-session')
            tabB.postMessage('second')
            tabB.close()
            delete window.BroadcastChannel
          } else window.dispatchEvent(notification==='focus' ? new window.Event('focus') : new window.StorageEvent('storage',{key:'mcms-session',newValue:'second'}))
          await sleep(30)
        })
        await settle(1600)
        assert.equal(cache.getQueryData(['session']).user.sessionKey,'second')
        assert.equal(cache.getQueryData(['private-canary']),undefined)
        assert.equal(document.querySelector('textarea'),null)
        assert.deepEqual(calls.filter(c=>c.method==='POST').map(c=>c.sessionKey),notification==='mismatch'?['first']:[])
      })
    }
    await t.test('bulk selection retains failed and unattempted rows',async t=>{
      const {MailWorkspacePage}=await server.ssrLoadModule('/src/pages/MailWorkspacePage.tsx')
      const user={name:'member',principalKey:'p',sessionKey:'s',admin:false}
      const items=['applied','applied_refresh_pending','failed','unattempted'].map((status,i)=>({id:String(i),mailboxId:box,mailboxUid:'incarnation',subject:status,from:box,to:box,receivedAt:'2026-01-01T00:00:00Z',snippet:'test'}))
      const {calls}=await mount(t,({path})=>{
        if(new URL(path, 'http://localhost').pathname === '/api/v1/mailboxes')return Response.json({mailboxes:[{id:box,address:box}]})
        if(path.includes('/messages?'))return Response.json({items,hasMore:false})
        if(path.endsWith('/bulk'))return Response.json({appliedCount:2,refreshPendingCount:1,failedCount:1,unattemptedCount:1,results:items.map(m=>({...m,status:m.subject}))})
        return Response.json({count:0,total:0})
      },h(MailWorkspacePage,{user}))
      await settle(30)
      const boxes=()=>[...document.querySelectorAll('input[aria-label^="选择邮件"]')]
      assert.equal(boxes().length,4)
      for(const checkbox of boxes()) await click(checkbox)
      await click([...document.querySelectorAll('button')].find(b=>b.textContent==='归档'&&b.closest('section')));await settle(20)
      assert.deepEqual(calls.find(c=>c.path.endsWith('/bulk')).body.items,items.map(({id,mailboxId,mailboxUid})=>({id,mailboxId,mailboxUid})))
      assert.deepEqual(boxes().map(b=>b.checked),[false,false,true,true]);assert.ok(document.body.textContent.includes('已处理 2 封，1 封索引同步中，1 封失败，1 封未尝试'))
    })
    await t.test('delivery logs accumulate cursor pages and reset for a new direction',async t=>{
      const {LogsPage}=await server.ssrLoadModule('/src/pages/LogsPage.tsx')
      const {calls}=await mount(t,({path})=>{
        if(path.endsWith('/domains'))return Response.json({domains:[]})
        const params=new URL(path,'http://localhost').searchParams
        const older=params.has('cursor'),filtered=params.get('direction')==='outbound'
        const subject=filtered?'filtered entry':older?'older entry':'first entry'
        return Response.json({entries:[{id:subject,subject,mailbox:box,direction:'outbound',from:box,timestamp:'2026-01-01T00:00:00Z',status:'sent'}],hasMore:!older&&!filtered,nextCursor:'opaque-page-two'})
      },h(LogsPage,{superAdmin:false,username:'scope'}))
      await click(button('加载更多'));assert.ok(document.body.textContent.includes('first entry'));assert.ok(document.body.textContent.includes('older entry'));assert.ok(calls.at(-1).path.includes('cursor=opaque-page-two'))
      await click(button('出站发信'));await settle(20);assert.ok(document.body.textContent.includes('filtered entry'));assert.equal(document.body.textContent.includes('older entry'),false);assert.equal(calls.at(-1).path.includes('cursor='),false)
    })
    await t.test('sidebar loads count, draft folder loads summaries and clicking fetches the body; switching identity clears cached private data',async t=>{
      const user={name:'same',principalKey:'old',sessionKey:'first',admin:false}
      const summary={...loaded,mailboxId:box,updatedAt:new Date().toISOString(),snippet:'summary'}
      const {cache,calls}=await mount(t,({path})=>{
        if(path.endsWith('/session'))return Response.json({user:null,configured:true})
        if(path.includes('/drafts/count'))return Response.json({count:1})
        if(path.includes('/drafts?'))return Response.json({items:[summary],total:1})
        if(path.endsWith('/drafts/row'))return Response.json({...summary,text:'full draft detail'})
        if(path.endsWith('capabilities'))return cap(true)
        if(new URL(path, 'http://localhost').pathname === '/api/v1/mailboxes')return Response.json({mailboxes:[{id:box,address:box}]})
        return Response.json({items:[],total:0})
      },h(App),cache=>cache.setQueryData(['session'],{user,configured:true}))
      assert.ok(calls.some(c=>c.path.includes('drafts/count')));assert.equal(calls.some(c=>c.path.includes('drafts?')),false)
      await click([...document.querySelectorAll('aside button')].find(b=>b.textContent.includes('草稿箱')))
      await settle(30);assert.ok(calls.some(c=>c.path.includes('drafts?')));assert.equal(calls.some(c=>c.path.endsWith('/drafts/row')),false)
      await click([...document.querySelectorAll('button')].find(b=>b.textContent.includes(loaded.subject)));assert.equal(document.querySelector('textarea').value,'full draft detail')
      for(const next of [{...user,sessionKey:'second'},{...user,principalKey:'new',sessionKey:'second'}]) {
        cache.setQueryData(['private-canary'], 'secret')
        await act(async()=>{cache.setQueryData(['session'],{user:next,configured:true});await sleep(30)})
        assert.equal(cache.getQueryData(['private-canary']),undefined);assert.equal(document.querySelector('textarea'),null)
      }
      cache.setQueryData(['private-canary'],'secret');await click(document.querySelector('[aria-label="退出登录"]'));assert.equal(cache.getQueryData(['private-canary']),undefined)
      await act(async()=>{cache.setQueryData(['session'],{user,configured:true});await sleep(20)})
      cache.setQueryData(['private-canary'],'secret');await act(async()=>window.dispatchEvent(new window.Event('mcms-session-expired')))
      assert.equal(cache.getQueryData(['private-canary']),undefined);assert.equal(cache.getQueryData(['session']).user,null)
    })
  } finally {await server.close();dom.window.close();delete globalThis.window;delete globalThis.document;delete globalThis.IS_REACT_ACT_ENVIRONMENT}
})
