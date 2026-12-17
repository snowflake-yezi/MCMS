import { expect, it } from 'vitest'
import { formatZoneRecords, toRelativeHost } from '../dnsZone'

const mx = { type: 'MX', name: 'test.snowye.fun', value: '10 mx.snowye.fun.' }
const external = { type: 'A', name: 'not-snowye.fun', value: '192.0.2.1' }
it.each([['snowye.fun', 'test'], ['test.snowye.fun', '@']])('copies records relative to %s', (zone, host) => {
  expect(toRelativeHost(mx.name, zone)).toEqual({ host, external: false })
  expect(toRelativeHost(external.name, zone).external).toBe(true)
  expect(formatZoneRecords([mx], [external], 'relative', zone).split('\n')).toEqual([
    expect.stringContaining(zone), `${host}\tMX\tmx.snowye.fun\t优先级 10`,
    expect.stringContaining('不属于当前根域'), 'not-snowye.fun\tA\t192.0.2.1',
  ])
  expect(formatZoneRecords([mx], [], 'fqdn', zone)).toBe('test.snowye.fun\tMX\t10 mx.snowye.fun.')
})

it('keeps the DKIM selector and only strips the selected zone from the host', () => {
  const selector = 'v1-ed25519-20261128._domainkey'
  const name = `${selector}.test.snowye.fun.`
  expect(toRelativeHost(name, 'snowye.fun')).toEqual({ host: `${selector}.test`, external: false })
  expect(toRelativeHost(name, 'test.snowye.fun')).toEqual({ host: selector, external: false })
})
