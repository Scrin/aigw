import { useEffect, type ReactNode } from 'react'
import type { RequestView } from '../api/types'
import { formatCost, formatCount, formatFull, formatSeconds, humanise } from '../lib/format'
import { traceLink } from '../lib/trace'
import { RequestBadge } from './badges'
import { elapsed, firstChunk, modelOf } from './RequestTable'

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-zinc-500">{label}</dt>
      <dd className="min-w-0 break-words text-zinc-200">{children}</dd>
    </>
  )
}

/** Everything known about one request, beside the page. Its text came from the request, so it's shown as text only. */
export default function RequestDrawer({
  v,
  now,
  traceTemplate,
  onClose,
}: {
  v: RequestView
  now: number
  traceTemplate?: string
  onClose: () => void
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])
  const m = modelOf(v)
  const link = traceLink(traceTemplate, v, now)
  return (
    <>
      {/* A click anywhere beside the drawer closes it. */}
      <div className="fixed inset-0 z-30 bg-black/40" onClick={onClose} data-testid="drawer-backdrop" aria-hidden />
      <aside
        role="dialog"
        aria-label={`Request ${v.id}`}
        className="fixed inset-y-0 right-0 z-40 w-full max-w-lg overflow-y-auto border-l border-zinc-800 bg-zinc-950 p-5 shadow-2xl"
      >
        <header className="mb-4 flex items-center justify-between gap-3">
          <h2 className="flex items-center gap-2 text-base font-semibold text-zinc-50">
            Request {v.id} <RequestBadge v={v} />
          </h2>
          <button type="button" onClick={onClose} className="text-zinc-400 hover:text-zinc-200" aria-label="Close">
            ✕
          </button>
        </header>
        <dl className="grid grid-cols-[9rem_1fr] gap-x-3 gap-y-1.5 text-sm">
          <Field label="Arrived">{formatFull(v.arrived)}</Field>
          {v.ended && <Field label="Ended">{formatFull(v.ended)}</Field>}
          <Field label="Client">{v.client}</Field>
          <Field label="Client address">{v.client_address}</Field>
          {v.user_agent && <Field label="User agent">{v.user_agent}</Field>}
          <Field label="API">{v.api}</Field>
          <Field label="Model">
            {m.named}
            {v.alias && <span className="text-zinc-500"> (alias)</span>}
          </Field>
          {m.real && <Field label="Routed to">{m.real}</Field>}
          {v.response_model && <Field label="Answered as">{v.response_model}</Field>}
          <Field label="Streamed">{v.stream ? 'yes' : 'no'}</Field>
          {v.status !== undefined && <Field label="Status">{v.status}</Field>}
          {v.phase === 'done' && <Field label="Outcome">{humanise(v.outcome ?? '')}</Field>}
          {v.phase === 'rejected' && <Field label="Refused">{humanise(v.outcome ?? '')}</Field>}
          {v.error_type && <Field label="Error">{humanise(v.error_type)}</Field>}
          <Field label="Duration">
            {formatSeconds(elapsed(v, now))}
            {v.duration === undefined && v.phase !== 'rejected' && <span className="text-zinc-500"> so far</span>}
          </Field>
          {firstChunk(v) !== undefined && <Field label="First chunk">{formatSeconds(firstChunk(v))}</Field>}
          {v.stream && <Field label="Chunks">{formatCount(v.chunks)}</Field>}
          {v.finish_reasons && <Field label="Finished">{v.finish_reasons.join(', ')}</Field>}
          <Field label="Attempts">{v.attempts}</Field>
          {v.retries?.map((r, i) => (
            <Field key={i} label={`Retry ${i + 1}`}>
              after {humanise(r.reason)}, waited {formatSeconds(r.wait)}
            </Field>
          ))}
          {v.usage && (
            <Field label="Tokens">
              {formatCount(v.usage.input)} in ({formatCount(v.usage.cache_read)} cached), {formatCount(v.usage.output)}{' '}
              out ({formatCount(v.usage.reasoning)} reasoning)
            </Field>
          )}
          {v.cost && (
            <Field label="Cost">
              {formatCost(v.cost.amount, v.cost.currency)}{' '}
              <span className="text-zinc-500">
                ({v.cost.source === 'local' ? 'configured price' : "backend's own"})
              </span>
            </Field>
          )}
          {v.cost_missing && <Field label="Cost">unknown: {humanise(v.cost_missing)}</Field>}
          <Field label="Trace">
            {v.trace_id ? (
              link ? (
                <a
                  href={link}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="font-mono text-violet-300 hover:underline"
                >
                  {v.trace_id}
                </a>
              ) : (
                <span className="font-mono select-all">{v.trace_id}</span>
              )
            ) : (
              <span className="text-zinc-500">not recorded</span>
            )}
          </Field>
        </dl>
      </aside>
    </>
  )
}
