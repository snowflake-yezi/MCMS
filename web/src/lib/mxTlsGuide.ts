interface GuideInput {
  mxHost: string
  webHost?: string
  envMxHost: string
  activeMxHost: string
  effectiveAddresses: string
  certDnsNames: string[]
}

export function dnsHost(input: string) {
  const host = input.trim().replace(/\.$/, '').toLowerCase()
  const labels = host.split('.')
  if (host.length > 253 || labels.length < 2 || /^\d+$/.test(labels.at(-1)!)) return null
  return labels.every(label => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)) ? host : null
}

const compose = 'docker compose --env-file /opt/mcms/shared/runtime.env -f /opt/mcms/current/deploy/receive.compose.yaml'
const lineage = '/etc/letsencrypt/live/mcms-receive'
const hook = '/etc/letsencrypt/renewal-hooks/deploy/mcms-receive'

function deployPEM(source: string) {
  return `cd /opt/mcms/shared/tls &&
install -m 0644 ${source}/fullchain.pem fullchain.pem.next &&
install -g 2000 -m 0640 ${source}/privkey.pem privkey.pem.next &&
mv fullchain.pem.next fullchain.pem &&
mv privkey.pem.next privkey.pem &&
${compose} exec -T caddy caddy reload --config /etc/caddy/Caddyfile --force &&
${compose} restart stalwart`
}

export function mxTlsGuide(input: GuideInput) {
  const mx = dnsHost(input.mxHost)
  if (!mx) return null
  const hosts = new Set<string>()
  for (const name of [input.webHost, input.envMxHost, input.activeMxHost, mx]) {
    if (!name) continue
    const host = dnsHost(name)
    if (!host) return null
    hosts.add(host)
  }
  // SANs come from an unverified peer. Show other names for review only.
  const otherNames = input.certDnsNames.filter(name => !hosts.has(name.toLowerCase()))
  return {
    dns: `为 ${mx} 添加 A / AAAA 记录，指向 ${input.effectiveAddresses || '你的服务器公网 IP'}。放行入站 TCP 25、80、443。`,
    otherNames,
    issue: `certbot certonly --webroot -w /opt/mcms/shared/acme --cert-name mcms-receive --expand ${[...hosts].map(h => `-d ${h}`).join(' ')}`,
    renew: `${deployPEM(lineage)} &&\ninstall -D -m 0755 /opt/mcms/current/deploy/receive-renew.sh ${hook} &&\ncertbot renew --dry-run`,
    pemCoverage: `证书须覆盖以下全部主机名：${[...hosts].join('、')}。`,
    importPEM: `# 移除旧 Certbot 自动续期钩子，避免后续自动续期静默覆盖你手动导入的证书\nrm -f ${hook} &&\n${deployPEM('/root/mcms-pem')}`,
  }
}
