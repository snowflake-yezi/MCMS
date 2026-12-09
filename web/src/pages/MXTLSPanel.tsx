import { useState, type ReactNode } from 'react'
import type { MXTLSReport } from '../api/types'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { CopyButton } from '../components/ui/CopyButton'
import { formatFullDateTime } from '../lib/format'
import { mxTlsGuide } from '../lib/mxTlsGuide'

const statusMeta = {
  ok: ['有效且匹配', 'success'], expiring: ['即将到期', 'warning'], mismatch: ['未覆盖此 MX 主机', 'warning'],
  expired: ['已过期', 'danger'], untrusted: ['证书链不受信任', 'danger'], no_starttls: ['未启用 STARTTLS', 'danger'], error: ['检测失败', 'danger'],
} as const

export function TLSBadge({ status, prefix, suffix }: { status?: MXTLSReport['status']; prefix?: string; suffix?: string }) {
  const [label, variant] = status ? statusMeta[status] : ['等待检测', 'neutral'] as const
  return <Badge variant={variant} dot>{prefix}{label}{suffix}</Badge>
}

function Step({ title, children, command }: { title: string; children?: ReactNode; command?: string }) {
  return <li className="space-y-2 border-l-2 border-indigo-500/30 pl-3">
    <div className="flex items-center justify-between gap-2"><h5 className="text-sm font-semibold">{title}</h5>{command && <CopyButton value={command} label="复制命令" />}</div>
    {children && <p className="text-xs leading-relaxed text-zinc-600 dark:text-zinc-300">{children}</p>}
    {command && <pre className="overflow-x-auto rounded-lg bg-zinc-950 p-3 text-xs leading-relaxed text-zinc-100"><code>{command}</code></pre>}
  </li>
}

function SetupGuide({ report, addresses, envMxHost, activeMxHost }: { report: MXTLSReport; addresses: string; envMxHost: string; activeMxHost: string }) {
  const [method, setMethod] = useState<'certbot' | 'pem'>('certbot')
  const guide = mxTlsGuide({ mxHost: report.mxHost, webHost: report.webHost, envMxHost, activeMxHost, effectiveAddresses: addresses, certDnsNames: report.dnsNames ?? [] })
  if (!guide) return <p role="alert">请确认 MX 与 Web 主机均为有效 DNS 主机名，再生成部署命令。</p>
  return <section className="space-y-4">
    <h4 className="text-sm font-semibold">分步 MX 证书配置教程</h4>
    <div className="flex flex-wrap gap-2">{(['certbot', 'pem'] as const).map(id => <Button key={id} size="xs" aria-pressed={method === id} variant={method === id ? 'primary' : 'outline'} onClick={() => setMethod(id)}>{id === 'certbot' ? '方式 A · Certbot 自动续期（推荐）' : '方式 B · 导入已有 PEM 证书'}</Button>)}</div>
    {method === 'certbot' ? <ol className="space-y-4">
      <Step title="步骤 1 · 配置 DNS 解析">{guide.dns} 确保 Caddy 对命令中每个域名的 HTTP 请求均开放 /.well-known/acme-challenge/。</Step>
      <Step title="步骤 2 · 签发或扩展公信证书" command={guide.issue}>在宿主机以 root 执行。{!report.webHost && '未配置 Web 主机名，如控制台共用证书，请补上其 -d 参数。'}{guide.otherNames.length > 0 && `当前证书还覆盖 ${guide.otherNames.join('、')}，请确认并保留仍需使用的域名。`} 若已停用 Caddy 且 80 端口空闲，可将 --webroot -w /opt/mcms/shared/acme 换成 --standalone；续期时也需释放该端口。</Step>
      <Step title="步骤 3 · 同步证书并安装续期钩子" command={guide.renew}>确保 Caddy 已启动，并启用宿主机 Certbot 续期定时任务。重启 Stalwart 时 SMTP 服务将短暂中断。</Step>
      <Step title="步骤 4 · 验收">点击「立即重新检测」，确认 25 端口证书显示「有效且匹配」。</Step>
    </ol> : <ol className="space-y-4">
      <Step title="步骤 1 · 准备 PEM 文件">从阿里云、腾讯云等服务商下载 Nginx / PEM 格式的公信证书。{guide.pemCoverage}{!report.webHost && '如控制台共用证书，还须覆盖其 Web 主机名。'}Cloudflare Origin CA 证书不适用于公网 SMTP。将服务器证书及完整中间链存为 fullchain.pem，与配套的 privkey.pem 一同上传至宿主机 root 专用目录 /root/mcms-pem。</Step>
      <Step title="步骤 2 · 安装证书并重载服务" command={guide.importPEM}>以 root 执行，确认两份文件均安装后再重启 Stalwart。</Step>
      <Step title="步骤 3 · 验收">点击「立即重新检测」，确认证书链可信且覆盖 {report.mxHost}。验收后清理临时私钥副本。</Step>
    </ol>}
  </section>
}

interface PanelProps {
  target: string; activeMxHost: string; envMxHost: string; report?: MXTLSReport; error?: string; busy: boolean
  addresses: string; readOnly?: boolean; recheck: () => void
}

export function MXTLSPanel({ target, activeMxHost, envMxHost, report, error, busy, addresses, readOnly, recheck }: PanelProps) {
  return <div className="space-y-5">
    <section className="space-y-3 rounded-xl border border-zinc-200 p-4 text-xs dark:border-white/10">
      <div className="flex flex-wrap items-center justify-between gap-2"><h4 className="text-sm font-semibold">实时 25 端口 STARTTLS 证书体检</h4><Button size="xs" variant="outline" loading={busy} onClick={recheck}>立即重新检测</Button></div>
      <div className="flex flex-wrap items-center gap-2"><span>{target !== activeMxHost ? `未保存预览（当前入口 ${activeMxHost}）` : '当前入口'}</span><code className="break-all">{target}</code><TLSBadge status={error ? 'error' : report?.status} /></div>
      {(error || report?.error) && <p role="alert" className="text-rose-600 dark:text-rose-300">{error || report?.error}</p>}
      {report && <>
        {report.notAfter && <><dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5">
          <dt>签发机构</dt><dd>{report.issuer || '—'}</dd>{report.subject && <><dt>主题</dt><dd>{report.subject}</dd></>}
          <dt>有效期</dt><dd>{report.notBefore && formatFullDateTime(report.notBefore)} ～ {formatFullDateTime(report.notAfter)}（剩余 {report.daysRemaining} 天）</dd>
        </dl>
        {report.dnsNames && <div className="flex flex-wrap gap-1.5"><span>证书覆盖域名</span>{report.dnsNames.map(name => {
          const matches = report.hostnameMatches && (name === report.mxHost || name === report.mxHost.replace(/^[^.]+\./, '*.'))
          return <Badge key={name} className="font-mono" variant={matches ? 'success' : 'neutral'}>{name}</Badge>
        })}</div>}
        {!report.hostnameMatches && <p className="font-medium text-amber-700 dark:text-amber-300">缺失目标 MX：{target}</p>}</>}
        <p className="text-zinc-500">检测时间 {formatFullDateTime(report.checkedAt)}</p>
      </>}
    </section>
    {report && !readOnly && <SetupGuide report={report} envMxHost={envMxHost} activeMxHost={activeMxHost} addresses={addresses} />}
    <p className="border-t border-zinc-200 pt-3 text-xs leading-relaxed text-zinc-500 dark:border-white/10">MCMS 容器以非特权 UID 65532 运行，仅通过 STARTTLS 只读检查服务端公钥证书。私钥由宿主机部署到 /opt/mcms/shared/tls/，控制面无法读取。</p>
  </div>
}
