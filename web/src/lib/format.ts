// How numbers, times and money read in the UI. Times are the browser's own timezone.

const counts = new Intl.NumberFormat('en-GB')
const compact = new Intl.NumberFormat('en-US', { notation: 'compact', maximumSignificantDigits: 3 })
const significant = new Intl.NumberFormat('en-GB', { maximumSignificantDigits: 3 })

/** "12,345" */
export const formatCount = (n: number) => counts.format(n)

/** "1.23k", "45.6M": en-US's abbreviations, as en-GB's lower-case m reads as metres. */
export const formatCompact = (n: number) => compact.format(n)

/** "320 ms", "1.25 s", "2 min 5 s", "1 h 4 min" */
export function formatSeconds(s: number | undefined): string {
  if (s === undefined || !Number.isFinite(s)) return '–'
  if (s < 1) return `${Math.round(s * 1000)} ms`
  if (s < 60) return `${significant.format(s)} s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} min ${Math.floor(s % 60)} s`
  return `${Math.floor(m / 60)} h ${m % 60} min`
}

/** "12.3/s", "0.05/s", "0/s" */
export function formatRate(perSecond: number): string {
  if (perSecond === 0) return '0/s'
  if (perSecond >= 1000) return `${compact.format(perSecond)}/s`
  return `${significant.format(perSecond)}/s`
}

const money = new Map<string, Intl.NumberFormat>()

function moneyFormat(currency: string, small: boolean): Intl.NumberFormat {
  const key = `${currency}/${small}`
  let f = money.get(key)
  if (!f) {
    const options: Intl.NumberFormatOptions = small ? { maximumSignificantDigits: 3 } : {}
    try {
      f = new Intl.NumberFormat('en-GB', { style: 'currency', currency, ...options })
    } catch {
      f = new Intl.NumberFormat('en-GB', { maximumSignificantDigits: 3 })
    }
    money.set(key, f)
  }
  return f
}

/** "€0.0012", "$3.40": a unit or more as the currency writes it, less to three significant figures, as single calls
 * cost fractions of a cent. */
export function formatCost(amount: number, currency: string): string {
  return moneyFormat(currency, Math.abs(amount) < 1 && amount !== 0).format(amount)
}

/** Costs by currency, as "€0.12 · $3.40", or "–". */
export function formatCosts(costs: Record<string, number> | undefined): string {
  const parts = Object.entries(costs ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([c, a]) => formatCost(a, c))
  return parts.length ? parts.join(' · ') : '–'
}

/** "45%", "0.3%" */
export function formatPercent(part: number, whole: number): string {
  if (whole === 0) return '–'
  return `${significant.format((part / whole) * 100)}%`
}

/** "1.5 MiB" */
export function formatBytes(n: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB']
  let i = 0
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024
    i++
  }
  return `${significant.format(n)} ${units[i]}`
}

const clock = new Intl.DateTimeFormat('en-GB', {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hourCycle: 'h23',
})
const full = new Intl.DateTimeFormat('en-GB', {
  day: 'numeric',
  month: 'short',
  year: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hourCycle: 'h23',
  timeZoneName: 'short',
})

/** "14:23:05" */
export const formatClock = (iso: string | number) => clock.format(new Date(iso))

/** "9 Dec 2026, 14:23:05 UTC" */
export const formatFull = (iso: string) => full.format(new Date(iso))

/** "3 s ago", "4 min ago", "2 h ago", "just now" */
export function formatAgo(iso: string | undefined, now: number): string {
  if (!iso) return 'never'
  const s = (now - Date.parse(iso)) / 1000
  if (s < 1) return 'just now'
  if (s < 60) return `${Math.floor(s)} s ago`
  if (s < 3600) return `${Math.floor(s / 60)} min ago`
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`
  return `${Math.floor(s / 86400)} d ago`
}

/** "3 d 4 h", "2 h 10 min", "45 s": how long since a moment. */
export const formatUptime = (iso: string, now: number) => formatSpan((now - Date.parse(iso)) / 1000)

/** "3 d 4 h", "2 h 10 min", "45 s": how long until a moment. */
export const formatUntil = (iso: string, now: number) => formatSpan((Date.parse(iso) - now) / 1000)

function formatSpan(seconds: number): string {
  const s = Math.max(0, seconds)
  if (s < 60) return `${Math.floor(s)} s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} min`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h} h ${m % 60} min`
  return `${Math.floor(h / 24)} d ${h % 24} h`
}

/** A label value as people read it: "status_503" → "status 503". */
export const humanise = (v: string) => v.replaceAll('_', ' ')
