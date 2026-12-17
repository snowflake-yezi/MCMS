import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { mockApi, renderConsole } from '../../test/renderConsole'
import { DomainsPage } from '../DomainsPage'

const mx = { name: 'test.snowye.fun', type: 'MX', value: '10 mx.snowye.fun.' }
const dkim = { name: `v1-ed25519-20261128._domainkey.${mx.name}`, type: 'TXT', value: 'v=DKIM1; p=abc' }
const verified = [mx, dkim].map(record => ({ ...record, status: 'ok' }))

function renderDNS(checks: typeof verified = [], superAdmin = false) {
  const user = userEvent.setup()
  const domains = [{ id: 'first', name: mx.name, enabled: true }, { id: 'second', name: 'mail.example.org', enabled: true }]
  mockApi(url => {
    if (url.pathname.endsWith('/domains')) return { domains }
    if (url.pathname.endsWith('/second/dns')) return { records: [{ ...mx, name: domains[1].name }], checks: [] }
    if (url.pathname.endsWith('/dns')) return { records: [mx, dkim], checks }
    return {}
  })
  renderConsole(<DomainsPage username="scoped" superAdmin={superAdmin} />, '/domains?selected=first')
  return user
}

const guideTitle = '域名与 DNS 新手教程'

it.each([true, false])('opens the active domain guide from the header and closes with Escape (superAdmin=%s)', async superAdmin => {
  const user = renderDNS([], superAdmin)
  await screen.findByRole('group', { name: '解析页' })
  expect(screen.queryByRole('dialog')).toBeNull()
  for (const name of ['删除域名', 'MX 与证书配置', '查域名注册', '同步内核', '接入域名']) {
    expect(Boolean(screen.queryByRole('button', { name }))).toBe(superAdmin)
  }
  const [header] = screen.getAllByRole('button', { name: '新手教程' })
  await user.click(header)
  const drawer = await screen.findByRole('dialog', { name: guideTitle })
  expect(within(drawer).getByText(`示例已自动代入：${mx.name}`)).toBeVisible()
  await user.keyboard('{Escape}')
  expect(drawer).not.toBeInTheDocument()
})

it.each([true, false])('opens the example guide from the empty state (superAdmin=%s)', async superAdmin => {
  const user = userEvent.setup()
  mockApi(url => url.pathname.endsWith('/domains') ? { domains: [] } : {})
  renderConsole(<DomainsPage username="new" superAdmin={superAdmin} />)
  await user.click(await screen.findByRole('button', { name: '看新手教程' }))
  const drawer = within(await screen.findByRole('dialog', { name: guideTitle }))
  expect(drawer.getByText(/当前为演示示例/)).toBeVisible()
  expect(drawer.getByRole('button', { name: 'mail.example.com' })).toBeVisible()
  expect(Boolean(screen.queryByRole('button', { name: '接入第一个域名' }))).toBe(superAdmin)
  if (superAdmin) {
    await user.click(drawer.getByRole('button', { name: '立即接入域名' }))
    expect(screen.queryByRole('dialog', { name: guideTitle })).toBeNull()
    expect(screen.getByLabelText('域名（无需前缀）')).toBeVisible()
  }
})

it('passes the selected zone to the guide from expanded, collapsed and FQDN hints', async () => {
  const user = renderDNS(verified)
  await user.click(await screen.findByRole('button', { name: '切换解析页' }))
  await user.click(screen.getByRole('button', { name: mx.name }))
  for (const mode of ['expanded', 'collapsed', 'fqdn']) {
    if (mode === 'collapsed') await user.click(screen.getByRole('button', { name: '收起' }))
    if (mode === 'fqdn') await user.click(screen.getByRole('button', { name: '完整域名 (FQDN)' }))
    const [, hint] = screen.getAllByRole('button', { name: '新手教程' })
    await user.click(hint)
    const drawer = within(await screen.findByRole('dialog', { name: guideTitle }))
    expect(drawer.getByRole('button', { name: mx.name, pressed: true })).toBeVisible()
    expect(drawer.getByRole('button', { name: '复制主机记录 @' })).toBeVisible()
    await user.click(drawer.getByRole('button', { name: 'snowye.fun' }))
    await user.click(drawer.getByRole('button', { name: '我知道了' }))
  }
})

it('checks the active domain from another tab and shows the updated DNS table', async () => {
  const user = userEvent.setup()
  const request = mockApi(url => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: mx.name, enabled: true }] }
    if (url.pathname.endsWith('/dns/check')) return { records: [mx], checks: [verified[0]] }
    if (url.pathname.endsWith('/dns')) return { records: [mx], checks: [] }
    return {}
  })
  renderConsole(<DomainsPage username="scoped" superAdmin={false} />)
  await user.click(await screen.findByRole('button', { name: '路由与域名状态' }))
  await user.click(screen.getByRole('button', { name: '新手教程' }))
  await user.click(await screen.findByRole('button', { name: '立即检查公网 DNS' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(await screen.findByText('按 snowye.fun 生成主机记录 · 全部记录已生效')).toBeVisible()
  expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/admin/domains/d/dns/check'), 'POST', {})
})

it('offers root-first DNS pages and shows the custom page field only on demand', async () => {
  const user = renderDNS()
  const zones = within(await screen.findByRole('group', { name: '解析页' }))
  expect(zones.getAllByRole('button').map(button => button.textContent)).toEqual(['snowye.fun', mx.name, '其他'])
  expect(zones.getByRole('button', { pressed: true })).toHaveTextContent(/^snowye\.fun$/)
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByRole('textbox')).toBeNull()
  await user.click(zones.getByRole('button', { name: '其他' }))
  const input = zones.getByRole('textbox', { name: '自定义解析页' })
  expect(input).toHaveFocus()
  await user.type(input, 'TEST.SNOWYE.FUN.')
  expect(screen.getByText(/服务商保存时/)).toHaveTextContent('末尾的 .test.snowye.fun，')
  await user.click(zones.getByRole('button', { name: '重置' }))
  expect(input).not.toBeInTheDocument()
  expect(zones.getByRole('button', { name: 'snowye.fun', pressed: true })).toBeVisible()
})

it('previews joined host names but copies only the bold host for each DNS page', async () => {
  const user = renderDNS()
  const row = within(await screen.findByRole('row', { name: /mx\.snowye\.fun/ }))
  const host = within(row.getByRole('cell', { name: /test\s*\.snowye\.fun/ }))
  await user.click(row.getByRole('button', { name: '复制 MX 记录值' }))
  expect(await navigator.clipboard.readText()).toBe('mx.snowye.fun')
  expect(host.getByText('test')).toHaveClass('font-semibold')
  expect(host.getByText('.snowye.fun')).toHaveClass('select-none', 'text-zinc-400')
  expect(host.getByRole('code').textContent).toBe(mx.name)
  expect(screen.queryByText(/生效域名：/)).toBeNull()
  await user.click(host.getByRole('button'))
  expect(await navigator.clipboard.readText()).toBe('test')
  expect(screen.getByText('已复制主机记录（填在 snowye.fun 下）')).toBeVisible()
  await user.click(screen.getByRole('button', { name: '复制全部' }))
  expect((await navigator.clipboard.readText()).split('\n')[1]).toBe('test\tMX\tmx.snowye.fun\t优先级 10')
  expect(screen.getByText('已复制主机记录（按 snowye.fun 解析页生成）')).toBeVisible()
  await user.click(screen.getByRole('button', { name: mx.name }))
  expect(host.getByText('@')).toHaveClass('font-semibold')
  expect(host.getByText(`(${mx.name})`)).toHaveClass('select-none')
  await user.click(host.getByRole('button'))
  expect(await navigator.clipboard.readText()).toBe('@')
})

it('hides DNS page controls and copies the full host in FQDN mode', async () => {
  const user = renderDNS()
  await user.click(await screen.findByRole('button', { name: '其他' }))
  await user.click(screen.getByRole('button', { name: '完整域名 (FQDN)' }))
  expect(screen.queryByRole('group', { name: '解析页' })).toBeNull()
  expect(screen.queryByRole('textbox')).toBeNull()
  expect(screen.getByText(/当前显示完整域名/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: `复制完整主机名 ${mx.name}` }))
  expect(await navigator.clipboard.readText()).toBe(mx.name)
})

it('collapses verified DNS hints until the user switches pages and can collapse again', async () => {
  const user = renderDNS(verified)
  expect(await screen.findByText('按 snowye.fun 生成主机记录 · 全部记录已生效')).toBeVisible()
  expect(screen.queryByRole('group', { name: '解析页' })).toBeNull()
  await user.click(screen.getByRole('button', { name: '切换解析页', expanded: false }))
  await user.click(screen.getByRole('button', { name: mx.name }))
  await user.click(screen.getByRole('button', { name: '收起', expanded: true }))
  expect(screen.getByText(`按 ${mx.name} 生成主机记录 · 全部记录已生效`)).toBeVisible()
})

it.each([
  { reason: 'missing', checks: [verified[0]] },
  { reason: 'stale', checks: [verified[0], { ...verified[1], value: 'old key' }] },
  { reason: 'failed', checks: [verified[0], { ...verified[1], status: 'error' }] },
])('keeps the DNS hint expanded for a $reason check', async ({ checks }) => {
  renderDNS(checks)
  expect(await screen.findByText('你在服务商打开的解析页：')).toBeVisible()
  expect(screen.queryByRole('button', { name: '切换解析页' })).toBeNull()
})

it('resets the selected DNS page, custom input and hint expansion when changing domains', async () => {
  const user = renderDNS(verified)
  await user.click(await screen.findByRole('button', { name: '切换解析页' }))
  await user.click(screen.getByRole('button', { name: mx.name }))
  await user.click(screen.getByRole('button', { name: '其他' }))
  await user.type(screen.getByRole('textbox'), 'other.test')
  await user.click(screen.getByRole('button', { name: /mail\.example\.org.*邮箱/ }))
  expect(await screen.findByRole('button', { name: 'example.org', pressed: true })).toBeVisible()
  expect(screen.queryByRole('textbox')).toBeNull()
  expect(screen.getByRole('button', { name: '复制主机记录 mail' })).toBeEnabled()
  await user.click(screen.getByRole('button', { name: /test\.snowye\.fun.*邮箱/ }))
  expect(await screen.findByText('按 snowye.fun 生成主机记录 · 全部记录已生效')).toBeVisible()
})

it('refreshes detection, then applies a manual shared entry to the DNS table', async () => {
  const base = '/api/v1/admin/ingress'
  const settings = { updatedAt: '2025-03-01T12:00:00Z', mxHost: '', envMxHost: 'mx.other.test', effectiveMxHost: 'mx.other.test', ipMode: 'auto',
    manualAddresses: '', envAddresses: '1.1.1.1', detectedAddresses: '', effectiveAddresses: '1.1.1.1', ipSource: 'env' }
  const request = mockApi((url, method, body) => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: 'mail.example.net', enabled: true }] }
    if (url.pathname.endsWith('/dns')) {
      const row = { type: 'A', name: settings.effectiveMxHost, value: settings.effectiveAddresses }
      return { records: [row], checks: settings.ipMode === 'auto' ? [{ ...row, status: 'ok' }] : [] }
    }
    if (url.pathname.endsWith('/tls')) return { mxHost: url.searchParams.get('host'), status: 'no_starttls', dnsNames: [], checkedAt: settings.updatedAt }
    if (url.pathname.endsWith('/detect')) Object.assign(settings, { manualAddresses: '1.0.0.1', updatedAt: '2025-03-02T12:00:00Z', detectedAddresses: '9.9.9.9', effectiveAddresses: '9.9.9.9', ipSource: 'detected' })
    if (method === 'PUT') Object.assign(settings, body, { effectiveAddresses: body.manualAddresses, ipSource: 'manual' })
    return settings
  })
  renderConsole(<DomainsPage username="owner" superAdmin />)
  expect(await screen.findByText(/共享入口已生效/)).toBeVisible()
  settings.mxHost = 'fresh.example.org'
  await userEvent.click(screen.getByRole('button', { name: 'MX 与证书配置' }))
  const modal = within(screen.getByRole('dialog'))
  const mx = modal.getByLabelText('MX 收信主机名')
  await waitFor(() => expect(mx).toHaveValue('fresh.example.org'))
  await userEvent.clear(mx)
  await userEvent.type(mx, 'edited.example.org')
  expect(modal.getByText(/25 端口 STARTTLS/)).toBeVisible()
  await userEvent.click(modal.getByRole('button', { name: '立即重新探测' }))
  expect(await modal.findByText('最近探测：9.9.9.9')).toBeVisible()
  expect(request).toHaveBeenCalledWith(new URL(`${base}/detect`, 'http://localhost'), 'POST', {})
  await userEvent.click(modal.getByLabelText('手动指定 IPv4 / IPv6'))
  expect(mx).toHaveValue('edited.example.org')
  expect(modal.getByPlaceholderText('例如 8.163.44.53')).toHaveValue('1.0.0.1')
  await userEvent.clear(modal.getByPlaceholderText('例如 8.163.44.53'))
  await userEvent.type(modal.getByPlaceholderText('例如 8.163.44.53'), '8.8.8.8')
  await userEvent.click(modal.getByRole('button', { name: '保存' }))
  expect(request).toHaveBeenCalledWith(new URL(base, 'http://localhost'), 'PUT', { expectedUpdatedAt: '2025-03-02T12:00:00Z', mxHost: 'edited.example.org', ipMode: 'manual', manualAddresses: '8.8.8.8' })
  const row = within(await screen.findByRole('row', { name: /8\.8\.8\.8/ }))
  expect(row.getByText('邮局共享入口')).toBeVisible()
  expect(row.getByText(/需在对应根域配置一次/)).toBeVisible()
})

it('previews an unsaved MX, switches deployment methods and rechecks the presented certificate', async () => {
  const active = 'mx.example.test', candidate = 'mx2.example.test'
  let matched = false
  const request = mockApi(url => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: 'example.test', enabled: true }] }
    if (url.pathname.endsWith('/dns')) return { records: [], checks: [] }
    if (url.pathname.endsWith('/tls')) {
      const mxHost = url.searchParams.get('host')
      const healthy = mxHost === active || matched
      return { mxHost, webHost: 'console.example.test', status: healthy ? 'ok' : 'mismatch',
        hostnameMatches: healthy, dnsNames: [healthy ? mxHost : 'old.example.test'], daysRemaining: 42,
        notAfter: '2030-01-01T00:00:00Z', checkedAt: '2026-01-01T00:00:00Z' }
    }
    return { effectiveMxHost: active, envMxHost: 'env.example.test', mxHost: active, ipMode: 'auto', effectiveAddresses: '192.0.2.25', envAddresses: '192.0.2.25' }
  })
  renderConsole(<DomainsPage username="owner" superAdmin />)
  await userEvent.click(await screen.findByRole('button', { name: /25 端口证书.*去配置/ }))
  const modal = within(screen.getByRole('dialog'))
  expect(await modal.findByText(/当前 MX 证书已就绪/)).toBeVisible()
  expect(modal.getByRole('status')).toHaveTextContent(`${active}（剩余 42 天）`)
  const toggle = modal.getByRole('button', { name: /展开配置教程/, expanded: false })
  expect(modal.queryByText(/^certbot certonly/)).not.toBeInTheDocument()
  await userEvent.click(toggle)
  expect(toggle).toHaveAttribute('aria-expanded', 'true')
  expect(modal.getByText(/^certbot certonly/)).toBeVisible()
  await userEvent.click(toggle)
  await userEvent.click(modal.getByRole('button', { name: 'MX 主机与公网 IP' }))
  const mx = modal.getByLabelText('MX 收信主机名')
  await userEvent.clear(mx)
  await userEvent.type(mx, candidate)
  await userEvent.click(modal.getByRole('button', { name: /MX TLS 证书配置指南/ }))
  expect(await modal.findByText('old.example.test')).toBeVisible()
  expect(modal.getByText(`缺失目标 MX：${candidate}`)).toBeVisible()
  expect(modal.queryByText(/当前 MX 证书已就绪/)).not.toBeInTheDocument()
  expect(modal.getByText('接新域名要重复配吗？')).toBeVisible()
  expect(modal.getByText(/请通过 SSH/)).toBeVisible()
  await userEvent.click(modal.getByText('常见问题与排查提示'))
  expect(modal.getByText(/检查云服务器/)).toHaveTextContent('192.0.2.25')
  expect(modal.getByText(/为什么申请命令里有多个 -d/)).toBeVisible()
  expect(modal.getByText(/为什么不能从网页上传私钥/)).toBeVisible()
  expect(modal.getByText(/未保存预览/)).toBeVisible()
  expect(modal.getByText(/^certbot certonly/)).toHaveTextContent(`-d console.example.test -d env.example.test -d ${active} -d ${candidate}`)
  await userEvent.click(modal.getByRole('button', { name: /导入已有 PEM/ }))
  expect(modal.getByText(/从阿里云/)).toHaveTextContent(`console.example.test、env.example.test、${active}、${candidate}`)
  expect(modal.getByText(/rm -f \/etc\/letsencrypt/)).toHaveTextContent('/root/mcms-pem')
  matched = true
  const before = request.mock.calls.length
  await userEvent.click(modal.getByRole('button', { name: '立即重新检测' }))
  await waitFor(() => expect(modal.queryByText('old.example.test')).not.toBeInTheDocument())
  expect(modal.getAllByText('有效且匹配').length).toBeGreaterThan(0)
  expect(request.mock.calls.slice(before).some(([url]) => url.searchParams.get('host') === candidate)).toBe(true)
})

it('renders a redacted certificate summary for a domain admin', async () => {
  const mxHost = 'mx.example.test'
  mockApi(url => {
    if (url.pathname.endsWith('/domains')) return { domains: [{ id: 'd', name: 'example.test', enabled: true }] }
    if (url.pathname.endsWith('/dns')) return { records: [], checks: [] }
    if (url.pathname.endsWith('/tls')) return { mxHost, status: 'ok', issuer: 'Test CA', hostnameMatches: true,
      notAfter: '2030-01-01T00:00:00Z', checkedAt: '2026-01-01T00:00:00Z' }
    return { effectiveMxHost: mxHost, effectiveAddresses: '192.0.2.25' }
  })
  renderConsole(<DomainsPage username="scoped" superAdmin={false} />)
  await userEvent.click(await screen.findByRole('button', { name: /25 端口证书.*查看/ }))
  const modal = within(screen.getByRole('dialog'))
  expect(await modal.findByText('Test CA')).toBeVisible()
  expect(modal.queryByText('证书覆盖域名')).not.toBeInTheDocument()
  expect(modal.queryByText('主题')).not.toBeInTheDocument()
  expect(modal.getByText('为什么要给 MX 配证书？')).toBeVisible()
  expect(modal.queryByRole('button', { name: /展开配置教程/ })).not.toBeInTheDocument()
  expect(modal.queryByText('分步 MX 证书配置教程')).not.toBeInTheDocument()
})

it('sets and clears the authorized domain quota override', async () => {
  const domain = { id: 'd', name: 'example.org', enabled: true, defaultQuotaBytes: null, effectiveDefaultQuotaBytes: 1024 ** 3 }
  const request = mockApi((url, method, body) => {
    if (method === 'PATCH') Object.assign(domain, body, { effectiveDefaultQuotaBytes: body.defaultQuotaBytes ?? 1024 ** 3 })
    if (url.pathname.endsWith('/domains')) return { domains: [domain] }
    if (url.pathname.endsWith('/dns')) return { records: [], checks: [] }
    return {}
  })
  renderConsole(<DomainsPage username="scoped" superAdmin={false} />)
  await userEvent.click(await screen.findByRole('button', { name: '路由与域名状态' }))
  for (const [name, bytes, caption] of [['5 GB', 5 * 1024 ** 3, '本域独立设置（5 GB）'], ['继承全站默认', null, '继承全站默认（1 GB）']] as const) {
    await userEvent.click(screen.getByRole('button', { name }))
    await userEvent.click(screen.getByRole('button', { name: '保存域名默认配额' }))
    expect(request).toHaveBeenCalledWith(new URL('http://localhost/api/v1/admin/domains/d'), 'PATCH', { defaultQuotaBytes: bytes })
    expect(await screen.findByText(caption)).toBeVisible()
  }
})

it('blocks dismissal during domain creation and selects the new domain on success', async () => {
  let finish!: () => void
  const pending = new Promise<void>(resolve => { finish = resolve })
  const domains = [{ id: 'first', name: 'old.test', enabled: true }]
  const domain = { id: 'second', name: 'new.test', enabled: true }
  mockApi(async (url, method) => {
    if (method === 'POST') { await pending; domains.push(domain); return { domain } }
    if (url.pathname.endsWith('/domains')) return { domains }
    return { records: [], checks: [] }
  })
  const { router } = renderConsole(<DomainsPage username="owner" superAdmin />, '/domains?add=1&selected=first')
  await userEvent.type(screen.getByLabelText('域名（无需前缀）'), domain.name)
  await userEvent.click(screen.getByRole('button', { name: '确认接入' }))
  const dialog = screen.getByRole('dialog')
  await waitFor(() => expect(within(dialog).getByText('取消')).toBeDisabled())
  await userEvent.keyboard('{Escape}')
  expect(dialog).toBeVisible()
  await userEvent.click(dialog.previousElementSibling!)
  expect(dialog).toBeVisible()
  await userEvent.click(within(dialog).getByLabelText('关闭弹窗'))
  expect(dialog).toBeVisible()
  expect(router.state.location.search).toBe('?add=1&selected=first')
  finish()
  await waitFor(() => expect(router.state.location.search).toBe('?selected=second'))
  expect(screen.queryByRole('dialog')).toBeNull()
})
