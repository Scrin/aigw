import type { ClientLimits, SpendingView } from '../api/types'
import { formatClock, formatCost, formatFull, formatUntil } from '../lib/format'
import { amountsText, formatUsed, periodOf, spendingState, spendingWindows, spentOf } from '../lib/spending'

const colour = { ok: 'var(--chart-1)', near: 'var(--status-warning)', used_up: 'var(--status-critical)' }

const dayMs = 86_400_000

/** How much of each of a client's spending limits is used: a bar per window, with its percentage and when it resets;
 * the amounts on hover. Without uses (none sent yet, or the client is held back), only the limits. */
export function SpendingUse({
  client,
  limits,
  uses,
  now,
}: {
  client: string
  limits: ClientLimits | null
  uses?: SpendingView[]
  now: number
}) {
  const spending = limits?.spending
  if (!spending) return <span className="text-zinc-500">no limit</span>
  return (
    <div className="grid min-w-52 gap-1.5">
      {spendingWindows.map((w) => {
        const limit = spending[w]
        if (!limit) return null
        const use = uses?.find((u) => u.window === w)
        if (!use) {
          return (
            <div key={w}>
              <span className="text-zinc-500">{periodOf[w]}</span> {amountsText(limit)}
            </div>
          )
        }
        const state = spendingState(use.used)
        const amounts = spentOf(limit, use).map((a) =>
          a.limit === undefined
            ? `${formatCost(a.spent, a.currency)} not counted: the limit has no amount in ${a.currency}`
            : `${formatCost(a.spent, a.currency)} of ${formatCost(a.limit, a.currency)}`,
        )
        const since = use.counted_since
        return (
          <div key={w} title={amounts.join('\n')}>
            <div className="flex items-baseline justify-between gap-3 whitespace-nowrap">
              <span>
                <span className="text-zinc-500">{periodOf[w]}</span>{' '}
                <span className="font-mono tabular-nums">{formatUsed(use.used)}</span>
                {state === 'used_up' && <span className="text-red-300"> used up</span>}
              </span>
              <span className="text-xs text-zinc-500" title={formatFull(use.resets)}>
                resets in {formatUntil(use.resets, now)}
              </span>
            </div>
            <div
              role="meter"
              aria-label={`${client}: spending this ${periodOf[w]}`}
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={Math.min(100, use.used * 100)}
              aria-valuetext={`${formatUsed(use.used)}: ${amounts.join(', ')}`}
              className="mt-0.5 h-1.5 overflow-hidden rounded-full"
              style={{ backgroundColor: `color-mix(in srgb, ${colour[state]} 25%, transparent)` }}
            >
              <div
                className="h-full rounded-full"
                style={{ width: `${Math.min(100, use.used * 100)}%`, backgroundColor: colour[state] }}
              />
            </div>
            {use.uncounted > 0 && (
              <div className="text-xs text-zinc-500">
                +{use.uncounted} {use.uncounted === 1 ? 'call' : 'calls'} of unknown cost
              </div>
            )}
            {since && (
              <div className="text-xs text-zinc-500">
                counted since {now - Date.parse(since) < dayMs ? formatClock(since) : formatFull(since)}, when aigw
                started
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}
