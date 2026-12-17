import { useState, type ReactNode } from 'react'
import { CheckCircle2, ChevronDown } from 'lucide-react'
import type { DNSCheck, DNSRecord, Domain } from '../api/types'
import { candidateZones, guessRootZone, parseMXValue, toRelativeHost } from '../lib/dnsZone'
import { TLSBadge } from '../pages/MXTLSPanel'
import { Badge } from './ui/Badge'
import { Button } from './ui/Button'
import { CopyButton } from './ui/CopyButton'
import { Drawer } from './ui/Drawer'

export interface DomainDnsGuideDrawerProps {
  open: boolean
  onClose: () => void
  domainName?: string
  initialZone?: string
  records?: DNSRecord[]
  checks?: DNSCheck[]
  domainHealth?: Domain['health']
  mxHost?: string
  mxAddresses?: string
  tlsStatus?: string
  superAdmin: boolean
  onOpenIngress?: (tab: 'ingress' | 'tls') => void
  onConnectDomain?: () => void
  onCheckDns?: () => void
}

const glossary = [
  ['MX', 'info', '必填 · 邮局门牌号', '告诉对方邮件服务器，发给这个域名的信要送到哪台机器。'],
  ['A', 'neutral', '必填 · 服务器 IP 地址', '把 MX 主机名指向服务器公网 IP（IPv6 用 AAAA）。共用外部入口时，只需在对应根域配一次。'],
  ['SPF', 'success', '推荐 · 发件白名单', '声明哪些服务器有权限代表你发信，减少被误判为垃圾邮件的机会。'],
  ['DKIM', 'violet', '推荐 · 电子防伪签名', '给发出的邮件加上加密签名，帮助对方验证来源，提高进入收件箱的机会。'],
  ['DMARC', 'info', '推荐 · 冒充处理策略', '告诉收件方，如果 SPF 和 DKIM 都没能证明发件人身份，该如何处理。'],
] as const

function Step({ number, title, done, children }: { number: number; title: string; done: boolean; children: ReactNode }) {
  return (
    <section className="space-y-3 rounded-xl border border-zinc-200/90 p-4 dark:border-white/10 dark:bg-white/[0.02]">
      <h3 className="flex items-center gap-2 text-[13px] font-semibold text-zinc-900 dark:text-zinc-100">
        {done ? (
          <CheckCircle2 role="img" aria-label={`第 ${number} 步已就绪`} className="size-5 shrink-0 text-emerald-500" />
        ) : (
          <span className="grid size-5 shrink-0 place-items-center rounded-full bg-indigo-500/10 text-xs text-indigo-700 dark:text-indigo-300">{number}</span>
        )}
        {title}
      </h3>
      {children}
    </section>
  )
}

function ZonePicker({ domain, zone, onSelect }: { domain: string; zone: string; onSelect: (zone: string) => void }) {
  const candidates = [...candidateZones(domain)].reverse()
  return (
    <>
      <p className="rounded-lg bg-indigo-500/[0.08] px-3 py-2 font-medium text-indigo-800 dark:text-indigo-200">
        你填的主机记录 + 服务商自动补的后缀 = 最终生效域名
      </p>
      {candidates.length === 1 ? (
        <p>你打开的就是 {domain} 的解析页。代表域名本身填 <strong>@</strong>，子记录只填前面的前缀，如 mx1、_dmarc。</p>
      ) : (
        <>
          <p>看看服务商后台顶部写的是哪个域名，点选对应的解析页。下方照抄示例会跟着切换。</p>
          <div role="group" aria-label="示例解析页" className="grid gap-2 sm:grid-cols-2">
            {candidates.map((candidate, index) => {
              const { host } = toRelativeHost(domain, candidate)
              return (
                <button
                  key={candidate}
                  type="button"
                  aria-label={candidate}
                  aria-pressed={zone === candidate}
                  onClick={() => onSelect(candidate)}
                  className="cursor-pointer space-y-1 rounded-lg border border-zinc-200 p-3 text-left transition-colors hover:border-indigo-400 aria-pressed:border-indigo-500 aria-pressed:bg-indigo-500/[0.06] dark:border-white/15 dark:hover:border-indigo-400 dark:aria-pressed:border-indigo-400"
                >
                  <span className="flex flex-wrap items-center gap-1.5">
                    <strong className="font-mono text-zinc-900 dark:text-zinc-100">{candidate}</strong>
                    <Badge variant={index === 0 ? 'info' : 'neutral'}>{index === 0 ? '最常见' : '仅单独托管时'}</Badge>
                  </span>
                  <span className="block">服务商自动补 <code>.{candidate}</code></span>
                  <span className="block">只需填 <strong className="font-mono text-indigo-700 dark:text-indigo-300">{host}</strong>{host === '@' && '（代表当前域名本身）'}</span>
                  <span className="block text-zinc-500 dark:text-zinc-400">最终生效 {domain}</span>
                </button>
              )
            })}
          </div>
        </>
      )}
      {!candidates.includes(zone) && (
        <p className="text-amber-700 dark:text-amber-300">当前使用自定义解析页 {zone}。请确认服务商自动补的后缀与它一致。 <button type="button" className="cursor-pointer underline" onClick={() => onSelect(candidates[0])}>使用 {candidates[0]}</button></p>
      )}
    </>
  )
}

const providers = ['阿里云 DNS', 'Cloudflare', '腾讯云 DNSPod', '其他服务商'] as const

function ProviderGuide({ host, priority, target }: { host: string; priority: string; target: string }) {
  const [provider, setProvider] = useState<typeof providers[number]>('阿里云 DNS')
  const cloudflare = provider === 'Cloudflare'
  const fields = [
    ['记录类型', 'MX'],
    [cloudflare ? '主机记录（名称）' : '主机记录', host],
    ['MX 优先级', priority],
    [cloudflare ? '记录值（邮件服务器）' : '记录值', target],
    ['线路或代理状态', cloudflare ? '仅 DNS（灰云）' : '默认'],
  ]
  return (
    <div className="space-y-2">
      <div role="group" aria-label="DNS 服务商" className="flex flex-wrap gap-1.5">
        {providers.map(name => (
          <Button key={name} size="xs" className="rounded-full" variant={provider === name ? 'primary' : 'outline'} aria-pressed={provider === name} onClick={() => setProvider(name)}>
            {name}
          </Button>
        ))}
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 rounded-lg bg-zinc-50 px-3 py-2 dark:bg-white/[0.04]">
        {fields.map(([label, value]) => (
          <div key={label} className="contents">
            <dt className="text-zinc-500 dark:text-zinc-400">{label}</dt>
            <dd className="font-mono font-medium text-zinc-900 dark:text-zinc-100">{value}</dd>
          </div>
        ))}
      </dl>
      <p className="rounded-lg border border-amber-500/20 bg-amber-500/[0.07] px-3 py-2 text-amber-900 dark:text-amber-200">
        <strong>{cloudflare ? '⚠️ 关键提醒' : '避坑提醒'}：</strong>
        {provider === '阿里云 DNS' && <>把 <strong>{priority}</strong> 单独填在「MX 优先级」框里，不要粘到记录值里。解析线路选「默认」，TTL 选「10 分钟」。</>}
        {cloudflare && <>MX 指向的 A / AAAA 记录（{target}）务必关闭橙色云朵代理，改为 <strong>「仅 DNS（灰云）」</strong>！否则外部邮件会被代理拦截，无法送达。</>}
        {provider === '腾讯云 DNSPod' && <>「MX 优先级」单独填 <strong>{priority}</strong>，记录值只填目标主机名（不含 {priority}），线路保持「默认」。</>}
        {provider === '其他服务商' && <>若服务商不会自动补后缀，要求写完整域名，请先切到页面右上角的 <strong>「完整域名 (FQDN)」</strong> 再复制。</>}
      </p>
    </div>
  )
}

function RecordPreview({ records, zone }: { records: DNSRecord[]; zone: string }) {
  return (
    <div className="overflow-x-auto rounded-lg border border-zinc-200 dark:border-white/10">
      <table aria-label="照抄示例" className="w-full min-w-96 table-fixed text-left text-xs">
        <thead className="bg-zinc-50 text-[11px] text-zinc-500 dark:bg-white/5 dark:text-zinc-400">
          <tr>
            <th className="w-14 p-2 font-medium">类型</th>
            <th className="p-2 font-medium">主机记录（点复制）</th>
            <th className="w-14 p-2 font-medium">优先级</th>
            <th className="p-2 font-medium">记录值（点复制）</th>
          </tr>
        </thead>
        <tbody>
          {records.map(record => {
            const { host, external } = toRelativeHost(record.name, zone)
            const mx = record.type === 'MX' ? parseMXValue(record.value) : null
            const value = mx?.target ?? record.value
            return (
              <tr key={record.type} className="border-t border-zinc-100 dark:border-white/[0.07]">
                <td className="p-2"><Badge variant={mx ? 'info' : 'neutral'}>{record.type}</Badge></td>
                <td className="p-2">
                  <div className="flex items-center gap-1">
                    <code className="font-semibold text-zinc-900 dark:text-zinc-100">{host}</code>
                    <CopyButton key={host} iconOnly className="shrink-0" label={`复制${external ? '完整主机名' : '主机记录'} ${host}`} value={host} />
                  </div>
                  {external && <span className="text-[11px] text-amber-700 dark:text-amber-300">外部域 · {mx ? '请切换解析页' : '邮局共享入口'}，请在 {guessRootZone(record.name)} 下配置</span>}
                </td>
                <td className="p-2 font-mono">{mx?.priority ?? '—'}</td>
                <td className="p-2">
                  <div className="flex items-center gap-1">
                    <code>{value}</code>
                    <CopyButton iconOnly className="shrink-0" label={`复制 ${record.type} 记录值`} value={value} />
                  </div>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

function GuideFAQ({ domain, root }: { domain: string; root: string }) {
  const [expanded, setExpanded] = useState<number | null>(null)
  const prefix = toRelativeHost(domain, root).host
  const questions = [
    prefix === '@'
      ? ['为什么主机记录要填 @ 而不是完整域名？', `@ 代表当前解析页本身。服务商会自动补上 ${root}，再写完整域名可能会重复后缀。`]
      : [`为什么选了 ${root}，下面反而显示 ${prefix}，感觉像反了？`, `选的是服务商会补上的部分。把 .${root} 从 ${domain} 末尾减掉，就只剩 ${prefix}。填完整域名可能会重复后缀。`],
    ['填完服务商好几分钟了，还是显示「待处理 / 未生效」怎么办？', '先核对解析页和主机记录，看看有没有重复后缀、优先级写进记录值或漏掉 TXT 内容。等缓存更新后再检查公网 DNS。仍未生效时，确认域名实际使用的是这家服务商的 DNS 服务器。'],
    ['DNS 已经全部变绿了，为什么还是收不到外部发来的邮件？', `先确认 ${domain} 已启用、收件地址已创建。再检查安全组和防火墙是否放行入站 TCP 25、收信服务是否运行，以及 MX 对应的 IP 是否关闭了代理。`],
    ['为什么 A 记录标着「外部域 / 邮局共享入口」？', '收信主机不在当前解析页下。请到该主机所属的解析页配置 IP，已有正确记录就不用重复添加。'],
    ['Catch-all 泛收件是什么，需要开启吗？', `它会把发往 ${domain} 下未创建地址的邮件转到指定邮箱。只收固定地址的信时建议关闭，避免收到更多垃圾邮件。`],
  ]
  return (
    <section className="divide-y divide-zinc-100 dark:divide-white/10">
      <h3 className="pb-2 text-sm font-semibold text-zinc-900 dark:text-zinc-100">常见踩坑 FAQ</h3>
      {questions.map(([question, answer], index) => (
        <div key={question}>
          <button type="button" className="group flex w-full cursor-pointer items-center justify-between gap-2 py-3 text-left font-medium hover:text-indigo-600 dark:hover:text-indigo-300" aria-expanded={expanded === index} onClick={() => setExpanded(expanded === index ? null : index)}>
            {question}<ChevronDown className="size-4 shrink-0 transition-transform group-aria-expanded:rotate-180" />
          </button>
          {expanded === index && <p className="pb-3 text-zinc-500 dark:text-zinc-400">{answer}</p>}
        </div>
      ))}
    </section>
  )
}

function CertificateStatus({ status }: { status: string }) {
  if (status === 'ok' || status === 'expiring' || status === 'mismatch' || status === 'expired' || status === 'untrusted' || status === 'no_starttls' || status === 'error') {
    return <TLSBadge prefix="25 端口证书 · " status={status} />
  }
  return <Badge>25 端口证书 · {status}</Badge>
}

function Guide({
  onClose, domainName, initialZone, records: dnsRecords, checks = [], domainHealth, mxHost, mxAddresses, tlsStatus,
  superAdmin, onOpenIngress, onConnectDomain, onCheckDns,
}: DomainDnsGuideDrawerProps) {
  const domain = domainName || 'mail.example.com'
  const root = guessRootZone(domain)
  const subdomain = domain === root ? `mail.${root}` : domain
  const [zone, setZone] = useState(initialZone || root)
  const ingressReady = Boolean(mxHost && mxAddresses)
  const records = domainName && dnsRecords ? dnsRecords : []
  const recordsVerified = records.length > 0 && records.every(r =>
    checks.some(c => c.type === r.type && c.name === r.name && c.value === r.value && c.status === 'ok'),
  )
  const verified = Boolean(domainName && (domainHealth === 'ok' || recordsVerified))
  const mx = records.find(r => r.type === 'MX')
  const address = records.find(r => r.type === 'A' || r.type === 'AAAA')
  const parsed = mx && parseMXValue(mx.value)
  const target = parsed?.target || (domainName && mxHost) || `mx1.${root}`
  const ip = (domainName && mxAddresses?.trim().split(/[,\s]+/)[0]) || '203.0.113.10'
  const ingressHost = mxHost || parsed?.target || (domainName ? '未设置主机名' : target)
  const ingressAddresses = mxAddresses || address?.value || (domainName ? '未设置 IP' : ip)
  const preview = records.length ? [mx, address].filter(r => r !== undefined) : [
    { type: 'MX', name: domain, value: `10 ${target}` },
    { type: ip.includes(':') ? 'AAAA' : 'A', name: target, value: ip },
  ]

  function proceed(action: () => void) {
    onClose()
    action()
  }

  return (
    <Drawer
      open width="lg" title="域名与 DNS 新手教程" onClose={onClose}
      footer={
        <>
          {domainName && onCheckDns && <Button size="sm" className="mr-auto" onClick={() => proceed(onCheckDns)}>立即检查公网 DNS</Button>}
          <Button variant="outline" size="sm" onClick={onClose}>我知道了</Button>
        </>
      }
    >
      <div className="space-y-4 text-xs leading-relaxed wrap-anywhere text-zinc-600 dark:text-zinc-300">
        <div className="space-y-2 rounded-xl bg-indigo-500/[0.06] p-4 dark:bg-indigo-500/10">
          {domainName ? (
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="info" className="whitespace-normal">示例已自动代入：{domain}</Badge>
              <Badge dot variant={verified ? 'success' : 'warning'}>{verified ? '全部 DNS 已生效' : `当前进度：${ingressReady ? 2 : 1}/5 步已就绪`}</Badge>
            </div>
          ) : <Badge variant="warning" className="whitespace-normal">当前为演示示例，接入你的域名后会自动替换成真实记录</Badge>}
          <p>跟着下面 5 步，一般 3–10 分钟就能让你的域名开始收发邮件。全程只需在你的域名服务商后台复制粘贴几条记录，不用手写配置文件。</p>
        </div>

        <Step number={1} title="确认收信入口（全站只需配一次）" done={ingressReady}>
          <dl className="grid gap-2 rounded-lg bg-zinc-50 p-3 sm:grid-cols-2 dark:bg-white/[0.04]">
            <div><dt>MX 主机名</dt><dd className="font-mono font-semibold">{ingressHost}</dd></div>
            <div><dt>服务器 IP</dt><dd className="font-mono font-semibold">{ingressAddresses}</dd></div>
          </dl>
          <p>多个邮箱域名可以共用同一个 MX 收信入口和 IP，不用每个域名都单独配置。</p>
          {superAdmin && onOpenIngress && <Button variant="outline" size="xs" onClick={() => proceed(() => onOpenIngress('ingress'))}>打开 MX 与证书配置</Button>}
        </Step>

        <Step number={2} title="接入你的邮箱域名" done={Boolean(domainName)}>
          <p>看你想用哪种邮箱地址，接入 @ 后面的域名。</p>
          <div className="space-y-1">
            <p><strong>主域名</strong> · <code>{root} → hi@{root}</code></p>
            <p><strong>子域名</strong> · <code>{subdomain} → hi@{subdomain}</code></p>
          </div>
          <p>不确定时推荐先用子域名（例如 mail.{root}），不会影响主站原有网站和邮箱。</p>
          {domainName && <Badge variant="success" className="whitespace-normal">已接入 {domainName}</Badge>}
          {!domainName && superAdmin && onConnectDomain && <Button size="xs" onClick={() => proceed(onConnectDomain)}>立即接入域名</Button>}
        </Step>

        <Step number={3} title="选对服务商里的「解析页」（最容易搞混！）" done={verified}>
          <ZonePicker domain={domain} zone={zone} onSelect={setZone} />
          {domainName && !mx && <Badge variant="warning">MX 示例仅演示填写格式</Badge>}
          <ProviderGuide host={toRelativeHost(mx?.name || domain, zone).host} priority={parsed?.priority || '10'} target={target} />
        </Step>

        <Step number={4} title="看懂这几种记录 & 照抄示例" done={verified}>
          <dl className="space-y-2.5">
            {glossary.map(([name, variant, label, explanation]) => (
              <div key={name} className="grid grid-cols-[4rem_1fr] gap-2">
                <dt><Badge variant={variant}>{name}</Badge></dt>
                <dd><strong>{label}</strong>：{explanation}</dd>
              </div>
            ))}
          </dl>
          <h4 className="font-semibold text-zinc-900 dark:text-zinc-100">照抄示例 · {zone} 解析页</h4>
          {domainName && !records.length && <p className="text-amber-700 dark:text-amber-300">暂未获取到推荐记录，以下仅演示格式。请等主表显示真实记录后再填写。</p>}
          <RecordPreview records={preview} zone={zone} />
          <p>SPF、DKIM、DMARC 的 TXT 记录较长，可在左侧「DNS & DKIM 体检」主表中逐条一键复制。</p>
        </Step>

        <Step number={5} title="检查生效、放行端口与配置 25 端口证书" done={verified}>
          <p>保存后通常 <strong>1–10 分钟</strong>生效（偶尔需要 30 分钟），无需重启服务器。点击「立即检查公网 DNS」核对结果。</p>
          <div className="space-y-1 rounded-lg bg-zinc-50 p-3 dark:bg-white/[0.04]">
            <strong>服务器防火墙 / 云安全组</strong>
            <ul className="list-disc space-y-1 pl-4 marker:text-indigo-500">
              <li><strong>入站 TCP 25（收信必填）</strong>：未放行时 DNS 全绿也收不到外部邮件。</li>
              <li><strong>入站 TCP 993（可选）</strong>：仅在需要外部客户端通过 IMAPS 导出邮件时放行。</li>
            </ul>
          </div>
          <p><strong>25 端口 STARTTLS 证书</strong>：很多主流邮箱服务商要求加密投递，建议为 MX 主机名 {mxHost || parsed?.target} 配置有效的 TLS 证书。</p>
          <div className="flex flex-wrap items-center gap-2">
            {tlsStatus && <CertificateStatus status={tlsStatus} />}
            {superAdmin && onOpenIngress && <Button variant="outline" size="xs" onClick={() => proceed(() => onOpenIngress('tls'))}>去配置 MX 证书</Button>}
          </div>
        </Step>
        <GuideFAQ domain={domain} root={root} />
      </div>
    </Drawer>
  )
}

export default function DomainDnsGuideDrawer(props: DomainDnsGuideDrawerProps) {
  if (!props.open) return null
  return <Guide key={`${props.domainName}:${props.initialZone}`} {...props} />
}
