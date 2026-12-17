import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import DomainDnsGuideDrawer, { type DomainDnsGuideDrawerProps } from '../DomainDnsGuideDrawer'
import { ToastProvider } from '../ui/Toast'

const domainName = 'test.snowye.fun'
const mxHost = 'mx1.test.snowye.fun'
const mxAddresses = '192.0.2.25'
const records = [
  { type: 'MX', name: domainName, value: `20 ${mxHost}.` },
  { type: 'A', name: mxHost, value: mxAddresses },
  { type: 'TXT', name: domainName, value: 'v=spf1 mx -all' },
]
const live = { domainName, mxHost, mxAddresses, records }

function showGuide(options: Partial<DomainDnsGuideDrawerProps> = {}) {
  const user = userEvent.setup()
  const actions = { onClose: vi.fn(), onConnectDomain: vi.fn(), onOpenIngress: vi.fn(), onCheckDns: vi.fn() }
  const guide = (props: Partial<DomainDnsGuideDrawerProps>) => (
    <ToastProvider><DomainDnsGuideDrawer open superAdmin {...actions} {...options} {...props} /></ToastProvider>
  )
  const { rerender } = render(guide({}))
  return { user, ...actions, update: (props: Partial<DomainDnsGuideDrawerProps>) => rerender(guide(props)) }
}

it('uses the example domain and offers connection only to a super admin', async () => {
  const { user, onClose, onConnectDomain, update } = showGuide({ superAdmin: false })
  expect(screen.getByText(/当前为演示示例/)).toBeVisible()
  expect(screen.getByRole('button', { name: 'mail.example.com' })).toBeVisible()
  expect(screen.getByRole('row', { name: /mx1\.example\.com/ })).toHaveTextContent('10')
  expect(screen.getByRole('row', { name: /203\.0\.113\.10/ })).toBeVisible()
  expect(screen.queryByRole('button', { name: '立即接入域名' })).toBeNull()
  expect(screen.queryByRole('button', { name: '立即检查公网 DNS' })).toBeNull()
  update({ superAdmin: true })
  await user.click(screen.getByRole('button', { name: '立即接入域名' }))
  expect(onClose).toHaveBeenCalledBefore(onConnectDomain)
})

it('compares root first and copies just the current host and the parsed MX target', async () => {
  const { user } = showGuide(live)
  expect(screen.getByText(`示例已自动代入：${domainName}`)).toBeVisible()
  const zones = within(screen.getByRole('group', { name: '示例解析页' }))
  const [root, sub] = zones.getAllByRole('button')
  expect(root).toHaveAccessibleName('snowye.fun')
  expect(root).toHaveTextContent('只需填 test')
  expect(sub).toHaveAccessibleName(domainName)
  expect(sub).toHaveTextContent('只需填 @')
  const mxRow = within(screen.getByRole('row', { name: /MX/ }))
  expect(mxRow.getByText('20')).toBeVisible()
  await user.click(mxRow.getByRole('button', { name: '复制 MX 记录值' }))
  expect(await navigator.clipboard.readText()).toBe(mxHost)
  for (const [zone, host] of [[root, 'test'], [sub, '@'], [root, 'test']] as const) {
    await user.click(zone)
    expect(zone).toHaveAttribute('aria-pressed', 'true')
    expect(mxRow.getByText(host)).toHaveClass('font-semibold')
    await user.click(mxRow.getByRole('button', { name: `复制主机记录 ${host}` }))
    expect(await navigator.clipboard.readText()).toBe(host)
  }
})

it('resets the selection for new initial zones, reopened guides and apex domains', async () => {
  const { user, update } = showGuide(live)
  update({ initialZone: domainName })
  expect(screen.getByRole('button', { name: domainName, pressed: true })).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'snowye.fun' }))
  update({ open: false, initialZone: domainName })
  expect(screen.queryByRole('dialog')).toBeNull()
  update({ initialZone: domainName })
  expect(screen.getByRole('button', { name: '复制主机记录 @' })).toBeVisible()
  update({ domainName: 'example.org', records: [], domainHealth: 'ok' })
  expect(screen.queryByRole('group', { name: '示例解析页' })).toBeNull()
  expect(screen.getByText(/你打开的就是 example.org 的解析页/)).toBeVisible()
  expect(screen.getByText('全部 DNS 已生效')).toBeVisible()
  expect(screen.getByText(/外部域 · 邮局共享入口/)).toBeVisible()
})

it('keeps the demo separate from ingress and labels missing live data until records arrive', () => {
  const { update } = showGuide({ mxHost, mxAddresses })
  expect(screen.getByRole('row', { name: /mx1\.example\.com/ })).toBeVisible()
  expect(screen.getByRole('row', { name: /203\.0\.113\.10/ })).toBeVisible()
  update({ domainName, mxHost: undefined, mxAddresses: undefined })
  expect(screen.getByText('未设置 IP')).toBeVisible()
  expect(screen.getByText(/暂未获取到推荐记录/)).toBeVisible()
  const shared = { type: 'AAAA', name: 'mx.other.test', value: '2001:db8::1' }
  update({ domainName, records: [{ ...records[0], value: '10 mx.other.test.' }, shared] })
  expect(screen.queryByText(/暂未获取到推荐记录/)).toBeNull()
  const row = within(screen.getByRole('row', { name: /AAAA/ }))
  expect(row.getByText('2001:db8::1')).toBeVisible()
  expect(row.getByText(/外部域 · 邮局共享入口/)).toHaveTextContent('other.test')
})

it('maps provider fields and highlights the Cloudflare grey-cloud requirement', async () => {
  const { user } = showGuide()
  expect(screen.getByRole('button', { name: '阿里云 DNS', pressed: true })).toBeVisible()
  expect(screen.getByText(/TTL 选/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Cloudflare' }))
  expect(screen.getByText(/务必关闭橙色云朵代理/)).toHaveTextContent('仅 DNS（灰云）')
  await user.click(screen.getByRole('button', { name: '腾讯云 DNSPod' }))
  expect(screen.getByText(/记录值只填目标主机名/)).toBeVisible()
  expect(screen.queryByText(/灰云/)).toBeNull()
  await user.click(screen.getByRole('button', { name: '其他服务商' }))
  expect(screen.getByText(/不会自动补后缀/)).toHaveTextContent('完整域名 (FQDN)')
})

it('starts with five collapsed questions and toggles one answer at a time', async () => {
  const { user } = showGuide(live)
  const questions = screen.getAllByRole('button', { expanded: false })
  expect(questions).toHaveLength(5)
  expect(questions[0]).toHaveTextContent('为什么选了 snowye.fun，下面反而显示 test')
  await user.click(questions[0])
  expect(questions[0]).toHaveAttribute('aria-expanded', 'true')
  expect(screen.getByText(/选的是服务商会补上的部分/)).toBeVisible()
  await user.click(questions[4])
  expect(questions[0]).toHaveAttribute('aria-expanded', 'false')
  expect(questions[4]).toHaveAttribute('aria-expanded', 'true')
  await user.click(questions[4])
  expect(screen.queryByRole('button', { expanded: true })).toBeNull()
})

it('requires matching checks and lets a domain admin recheck without configuring ingress', async () => {
  const checks = records.map(record => ({ ...record, status: 'ok' as const }))
  const { user, update, onClose, onCheckDns } = showGuide({ ...live, superAdmin: false, checks: [...checks.slice(0, 2), { ...checks[2], value: 'old' }] })
  expect(screen.getByText('当前进度：2/5 步已就绪')).toBeVisible()
  update({ checks })
  expect(screen.getByText('全部 DNS 已生效')).toBeVisible()
  expect(screen.getAllByRole('img', { name: /步已就绪/ })).toHaveLength(5)
  expect(screen.queryByRole('button', { name: /打开 MX 与证书配置|去配置 MX 证书/ })).toBeNull()
  await user.click(screen.getByRole('button', { name: '立即检查公网 DNS' }))
  expect(onClose).toHaveBeenCalledBefore(onCheckDns)
})

it.each([['打开 MX 与证书配置', 'ingress'], ['去配置 MX 证书', 'tls']])('closes before opening %s', async (label, tab) => {
  const { user, onClose, onOpenIngress } = showGuide({ ...live, tlsStatus: 'expired' })
  expect(screen.getByText(/25 端口证书 · 已过期/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: label }))
  expect(onClose).toHaveBeenCalledBefore(onOpenIngress)
  expect(onOpenIngress).toHaveBeenCalledWith(tab)
})
