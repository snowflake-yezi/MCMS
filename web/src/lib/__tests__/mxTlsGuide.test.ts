import { describe, expect, it } from 'vitest'
import { mxTlsGuide } from '../mxTlsGuide'

const input = { envMxHost: 'MX.Example.Test.', activeMxHost: 'mx.example.test', mxHost: 'mx.example.test', effectiveAddresses: '192.0.2.25', certDnsNames: ['old.example.test', 'bad;command'] }

describe('MX TLS deployment guide', () => {
  it('preserves the web name, normalizes duplicates and keeps observed SANs out of shell commands', () => {
    const guide = mxTlsGuide({ ...input, webHost: 'console.example.test' })!
    expect(guide.issue).toMatch(/--expand -d console\.example\.test -d mx\.example\.test$/)
    expect(guide.otherNames).toEqual(input.certDnsNames)
    for (const webHost of [undefined, 'MX.Example.Test.']) {
      expect(mxTlsGuide({ ...input, webHost })!.issue.split(' -d ').slice(1)).toEqual([input.mxHost])
    }
  })

  it('preserves all configured names during migration in both deployment methods', () => {
    const hosts = ['web.example.test', 'env.example.test', 'active.example.test', input.mxHost]
    const guide = mxTlsGuide({ ...input, webHost: hosts[0], envMxHost: hosts[1], activeMxHost: hosts[2] })!
    expect(guide.issue.split(' -d ').slice(1)).toEqual(hosts)
    expect(guide.pemCoverage).toContain(hosts.join('、'))
  })

  it.each(['$(touch file).test', '-opt.example.test', 'host;echo.test', 'a..test', '127.0.0.1', '*.test', 'a'.repeat(64) + '.test', 'a.test\ncommand'])('rejects invalid DNS argument %j', host => {
    expect(mxTlsGuide({ ...input, mxHost: host })).toBeNull()
    expect(mxTlsGuide({ ...input, webHost: host })).toBeNull()
    expect(mxTlsGuide({ ...input, envMxHost: host })).toBeNull()
    expect(mxTlsGuide({ ...input, activeMxHost: host })).toBeNull()
  })

  it('generates host deployment commands for managed and imported PEM files', () => {
    const guide = mxTlsGuide(input)!
    expect(guide.dns).toContain(input.effectiveAddresses)
    expect(guide.renew).toContain('/etc/letsencrypt/live/mcms-receive/fullchain.pem')
    expect(guide.renew).toContain('certbot renew --dry-run')
    expect(guide.importPEM).toMatch(/rm -f \/etc\/letsencrypt\/renewal-hooks\/deploy\/mcms-receive &&\ncd \/opt\/mcms\/shared\/tls &&\ninstall/)
    expect(guide.importPEM).toContain('install -g 2000 -m 0640 /root/mcms-pem/privkey.pem privkey.pem.next')
    for (const script of [guide.renew, guide.importPEM]) {
      expect(script).toContain('mv privkey.pem.next privkey.pem')
      expect(script).toContain('exec -T caddy caddy reload')
      expect(script).toContain('restart stalwart')
    }
  })
})
