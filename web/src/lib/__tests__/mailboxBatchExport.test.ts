import { describe, expect, it } from 'vitest'
import { batchCredentials, serializeAccounts, validImapHost, validImapPort } from '../mailboxBatchExport'

const accounts = [{ email: 'team1@example.org', password: 'ab,"cd"' }]

describe('mailbox batch export', () => {
  it('projects only newly returned credentials and uses the same four columns in both formats', () => {
    const selected = batchCredentials({
      created: 2, failed: 1,
      results: [
        { address: accounts[0].email, password: accounts[0].password },
        { address: 'masked@example.org' },
        { address: 'failed@example.org', error: '未创建', password: 'discard' },
      ],
    })
    expect(selected).toEqual(accounts)
    expect(serializeAccounts(selected, '', '993', 'csv')).toBe(
      'email,password,imap_host,imap_port\r\n"team1@example.org","ab,""cd""","",993\r\n',
    )
    expect(JSON.parse(serializeAccounts(selected, 'imap.example.org', '143', 'json'))).toEqual([
      { ...accounts[0], imap_host: 'imap.example.org', imap_port: 143 },
    ])
    expect(() => serializeAccounts([], '', '993', 'json')).toThrow()
  })

  it('rejects spreadsheet expressions without altering real passwords in JSON', () => {
    for (const password of ['=1+1', ' +1', '-2', '@mail', '\ttext', '\n=1', '\u200b＝2', '＋2', '－3', '＠test']) {
      const row = { ...accounts[0], password }
      expect(() => serializeAccounts([row], '', '993', 'csv')).toThrow(/CSV/)
      expect(JSON.parse(serializeAccounts([row], '', '993', 'json'))[0].password).toBe(password)
    }
    expect(() => serializeAccounts([{ ...accounts[0], email: '=1@example.org' }], '', '993', 'csv')).toThrow(/CSV/)
  })

  it('permits blank, DNS and IPv4 hosts and rejects invalid settings for both downloads', () => {
    for (const host of ['', 'imap.example.org', 'mx-1.EXAMPLE.internal', '192.0.2.1']) expect(validImapHost(host)).toBe(true)
    for (const port of ['1', '993', '65535']) expect(validImapPort(port)).toBe(true)
    for (const format of ['csv', 'json'] as const) {
      for (const host of ['   ', 'https://example.org', 'mx:993', 'mx.test/a', 'u@mx.test', 'a..b', '-mx.test', 'mx-.test',
        'mail test', '127.0.0.999', 'a'.repeat(64) + '.test', '=1', '+2', '@foo', 'mx\ntest']) {
        expect(() => serializeAccounts(accounts, host, '993', format)).toThrow()
      }
      for (const port of ['', '0', '-1', '65536', '993.5', '1e3', '+1', '=1', ' 993']) {
        expect(() => serializeAccounts(accounts, '', port, format)).toThrow()
      }
    }
  })
})
