import type { Amounts, ClientLimits, SpendingView, SpendingWindow } from '../api/types'

/** The windows a spending limit may be set for, the shortest first. */
export const spendingWindows: SpendingWindow[] = ['daily', 'weekly', 'monthly']

/** A window's length in words: "day". */
export const periodOf: Record<SpendingWindow, string> = { daily: 'day', weekly: 'week', monthly: 'month' }

/** The part of a limit from which its use shows as a warning, as the alert rules have it. */
const nearlyUsed = 0.8

/** How a limit stands: aigw refuses calls from all of it. */
export const spendingState = (used: number): 'ok' | 'near' | 'used_up' =>
  used >= 1 ? 'used_up' : used >= nearlyUsed ? 'near' : 'ok'

/** "75%", "99.9%", "<0.1%": rounded down, so a limit reads 100% only once it's used up. */
export function formatUsed(used: number): string {
  if (used > 0 && used < 0.001) return '<0.1%'
  // The sum of a few divisions may fall short of a round number by less than anyone spends.
  return `${(Math.floor(used * 1000 + 1e-6) / 10).toLocaleString('en-GB')}%`
}

const byCurrency = (a: Amounts) => Object.entries(a).sort(([x], [y]) => x.localeCompare(y))

/** Amounts as configured, to the last digit: "1 EUR or 1.2 USD". */
export const amountsText = (a: Amounts) =>
  byCurrency(a)
    .map(([currency, n]) => `${n} ${currency}`)
    .join(' or ')

/** A client's limits as configured: "daily 1 EUR or 1.2 USD, monthly 20 EUR"; "none" without any. */
export function limitsText(l: ClientLimits | null | undefined): string {
  const parts = spendingWindows.flatMap((w) => {
    const a = l?.spending?.[w]
    return a ? [`${w} ${amountsText(a)}`] : []
  })
  return parts.length ? parts.join(', ') : 'none'
}

/** What was spent against each amount of a limit, and what doesn't count: a limit has no amount in its currency. */
export function spentOf(limit: Amounts, use: SpendingView): { currency: string; spent: number; limit?: number }[] {
  const listed = byCurrency(limit).map(([currency, n]) => ({ currency, spent: use.spent[currency] ?? 0, limit: n }))
  const unlisted = byCurrency(use.spent)
    .filter(([currency]) => limit[currency] === undefined)
    .map(([currency, spent]) => ({ currency, spent }))
  return [...listed, ...unlisted]
}
