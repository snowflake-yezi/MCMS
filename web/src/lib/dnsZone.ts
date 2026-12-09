import type { DNSRecord } from '../api/types'

export type DNSHostMode = 'relative' | 'fqdn'

const MULTI_PART_TLDS = new Set([
  'co.uk',
  'org.uk',
  'ac.uk',
  'com.cn',
  'net.cn',
  'org.cn',
  'gov.cn',
  'edu.cn',
  'com.hk',
  'com.tw',
  'com.sg',
  'com.au',
  'co.jp',
  'ne.jp',
  'or.jp',
  'co.kr',
  'com.br',
  'co.nz',
  'co.za', 'org.za', 'net.za', 'com.my', 'com.mx', 'com.ar', 'com.tr', 'com.vn',
  'co.id', 'co.th', 'co.in', 'net.au', 'org.au', 'org.nz', 'net.nz', 'gov.uk',
  'co.il', 'com.ua', 'com.pl', 'org.tw', 'edu.tw', 'org.hk',
])

export function guessRootZone(domainName: string): string {
  const clean = domainName.trim().toLowerCase().replace(/\.$/, '')
  const parts = clean.split('.').filter(Boolean)
  if (parts.length <= 2) return clean
  const lastTwo = parts.slice(-2).join('.')
  if (MULTI_PART_TLDS.has(lastTwo) && parts.length >= 3) {
    return parts.slice(-3).join('.')
  }
  return lastTwo
}

export function candidateZones(domain: string) {
  const root = guessRootZone(domain)
  const labels = domain.trim().toLowerCase().replace(/\.$/, '').split('.')
  return labels.map((_, i) => labels.slice(i).join('.')).filter(zone => zone === root || zone.endsWith('.' + root))
}

export function needsZoneConfirmation(domain: string, mode: DNSHostMode) {
  return mode === 'relative' && domain.split('.').filter(Boolean).length >= 3
}

export function toRelativeHost(recordName: string, zoneRoot: string): { host: string; external: boolean } {
  const fqdn = recordName.trim().toLowerCase().replace(/\.$/, '')
  const zone = zoneRoot.trim().toLowerCase().replace(/\.$/, '')
  if (!zone) return { host: fqdn, external: false }
  if (fqdn === zone) return { host: '@', external: false }
  if (fqdn.endsWith('.' + zone)) {
    return { host: fqdn.slice(0, -(zone.length + 1)), external: false }
  }
  return { host: fqdn, external: true }
}

export function parseMXValue(value: string): { priority: string; target: string } | null {
  const m = value.trim().match(/^(\d+)\s+(.+?)\.?$/)
  if (!m) return null
  return { priority: m[1], target: m[2] }
}

export function formatZoneRecords(inside: DNSRecord[], outside: DNSRecord[], hostMode: DNSHostMode, effectiveZone: string) {
  const line = (r: DNSRecord) => {
    if (hostMode === 'fqdn') return `${r.name}\t${r.type}\t${r.value}`
    const rel = toRelativeHost(r.name, effectiveZone)
    const mx = r.type === 'MX' ? parseMXValue(r.value) : null
    const val = mx ? `${mx.target}\t优先级 ${mx.priority}` : r.value
    return `${rel.host}\t${r.type}\t${val}`
  }
  const header = hostMode === 'relative' ? [`# 主机记录按托管根域 ${effectiveZone} 生成，请确认与 DNS 控制台一致`] : []
  return [...header, ...inside.map(line), ...(outside.length ? [`# 以下记录不属于当前根域 (${effectiveZone})，请在对应主机根域中配置`, ...outside.map(line)] : [])].join('\n')
}
