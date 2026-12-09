import type { RequestView } from '../api/types'

/** The link to a request's trace from ui.links.trace's template, or undefined without a template or a trace ID. The
 * values are hex digits and decimal numbers, so they go in as they are. */
export function traceLink(template: string | undefined, v: RequestView, now: number): string | undefined {
  if (!template || !v.trace_id) return undefined
  const start = Date.parse(v.arrived)
  const end = v.ended ? Date.parse(v.ended) : now
  return template
    .replaceAll('{trace_id}', v.trace_id)
    .replaceAll('{start_ms}', String(start))
    .replaceAll('{end_ms}', String(end))
}
