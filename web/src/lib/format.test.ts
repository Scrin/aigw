import { describe, expect, it } from 'vitest'
import {
  formatAgo,
  formatCost,
  formatCosts,
  formatPercent,
  formatRate,
  formatSeconds,
  formatUntil,
  formatUptime,
} from './format'

describe('formatting', () => {
  it('reads durations as people do', () => {
    expect(formatSeconds(0.32)).toBe('320 ms')
    expect(formatSeconds(1.25)).toBe('1.25 s')
    expect(formatSeconds(125)).toBe('2 min 5 s')
    expect(formatSeconds(3840)).toBe('1 h 4 min')
    expect(formatSeconds(undefined)).toBe('–')
  })

  it('writes rates per second', () => {
    expect(formatRate(0)).toBe('0/s')
    expect(formatRate(0.0512)).toBe('0.0512/s')
    expect(formatRate(12.34)).toBe('12.3/s')
    expect(formatRate(4567)).toBe('4.57K/s')
  })

  it('writes small costs to three figures', () => {
    expect(formatCost(0.000007, 'EUR')).toBe('€0.000007')
    expect(formatCost(3.4, 'USD')).toBe('US$3.40')
    expect(formatCosts({ USD: 1, EUR: 2 })).toBe('€2.00 · US$1.00')
    expect(formatCosts({})).toBe('–')
  })

  it('writes shares, ages and uptimes', () => {
    expect(formatPercent(1, 3)).toBe('33.3%')
    expect(formatPercent(1, 0)).toBe('–')
    const now = Date.parse('2026-12-09T10:00:00Z')
    expect(formatAgo('2026-12-09T09:59:55Z', now)).toBe('5 s ago')
    expect(formatAgo(undefined, now)).toBe('never')
    expect(formatUptime('2026-12-07T08:00:00Z', now)).toBe('2 d 2 h')
    expect(formatUntil('2026-12-10T00:00:00Z', now)).toBe('14 h 0 min')
    expect(formatUntil('2026-12-09T09:59:59Z', now)).toBe('0 s')
  })
})
