import type { GroupView, Slot } from '../api/types'

/** The sum of a record's values. */
export const sum = (r: Record<string, number> | undefined) => Object.values(r ?? {}).reduce((a, b) => a + b, 0)

/** A group's requests that didn't end ok. */
export const failures = (g: GroupView) => g.requests - (g.outcomes.ok ?? 0)

/** A group's mean duration, in seconds, or undefined before any. */
export const meanDuration = (g: GroupView) => (g.requests ? g.duration_sum / g.requests : undefined)

/** A group's mean time to first chunk, over the streams that had one. */
export const meanTTFC = (g: GroupView) => (g.ttfc_count ? g.ttfc_sum / g.ttfc_count : undefined)

/** Slots as a chart's times and per-second series. */
export function perSecond(slots: Slot[], resolution: number, pick: (s: Slot) => number): number[] {
  return slots.map((s) => pick(s) / resolution)
}

export const timesOf = (slots: Slot[]) => slots.map((s) => Date.parse(s.at))
