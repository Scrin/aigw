import { describe, expect, it } from 'vitest'
import { formatUsed, limitsText, spendingState, spentOf } from './spending'

describe('spending limits', () => {
  it('reads as used up only once it is', () => {
    expect(formatUsed(0)).toBe('0%')
    expect(formatUsed(0.0004)).toBe('<0.1%')
    expect(formatUsed(0.75)).toBe('75%')
    expect(formatUsed(0.57)).toBe('57%')
    expect(formatUsed(0.99999)).toBe('99.9%')
    expect(formatUsed(1)).toBe('100%')
    expect(formatUsed(12.5)).toBe('1,250%')
    expect(spendingState(0.79)).toBe('ok')
    expect(spendingState(0.8)).toBe('near')
    expect(spendingState(0.99999)).toBe('near')
    expect(spendingState(1)).toBe('used_up')
  })

  it('writes limits to the last digit', () => {
    expect(limitsText({ spending: { monthly: { EUR: 20 }, daily: { USD: 1.2345, EUR: 1 } } })).toBe(
      'daily 1 EUR or 1.2345 USD, monthly 20 EUR',
    )
    expect(limitsText(null)).toBe('none')
  })

  it('tells what counts from what does not', () => {
    const use = {
      window: 'daily',
      used: 0.5,
      spent: { EUR: 0.5, GBP: 3 },
      uncounted: 0,
      began: '',
      resets: '',
    } as const
    expect(spentOf({ EUR: 1, USD: 1.2 }, use)).toEqual([
      { currency: 'EUR', spent: 0.5, limit: 1 },
      { currency: 'USD', spent: 0, limit: 1.2 },
      { currency: 'GBP', spent: 3 },
    ])
  })
})
