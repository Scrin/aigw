import { memo } from 'react'
import type { RequestView } from '../api/types'
import { formatClock, formatCompact, formatCost, formatSeconds } from '../lib/format'
import { RequestBadge } from './badges'

/** A request's model as the client named it, and what it resolved to when that differs. */
export function modelOf(v: RequestView): { named: string; real?: string } {
  const named = v.model ?? '–'
  const real = v.backend && v.backend_model ? `${v.backend}/${v.backend_model}` : undefined
  return { named, real: real && real !== named ? real : undefined }
}

/** How long a request took (to its refusal, for one refused), or has taken so far while in flight. */
export function elapsed(v: RequestView, now: number): number {
  return v.duration ?? Math.max(0, ((v.ended ? Date.parse(v.ended) : now) - Date.parse(v.arrived)) / 1000)
}

/** The time to a request's first chunk: as aigw measured it at the end, or while it streams, since it arrived. */
export function firstChunk(v: RequestView): number | undefined {
  if (v.ttfc) return v.ttfc
  return v.first_chunk ? (Date.parse(v.first_chunk) - Date.parse(v.arrived)) / 1000 : undefined
}

const Row = memo(function Row({ v, now, onPick }: { v: RequestView; now: number; onPick: (id: string) => void }) {
  const m = modelOf(v)
  const live = v.phase !== 'done' && v.phase !== 'rejected'
  return (
    <tr
      className="cursor-pointer border-t border-zinc-800/70 hover:bg-zinc-800/40"
      onClick={() => onPick(v.id)}
      tabIndex={0}
      onKeyDown={(e) => {
        if (e.key === 'Enter') onPick(v.id)
      }}
    >
      <td className="py-1.5 pr-3 font-mono text-zinc-400 tabular-nums">{formatClock(v.arrived)}</td>
      <td className="pr-3">{v.client}</td>
      <td className="pr-3 font-mono text-xs text-zinc-400">{v.client_address}</td>
      <td className="max-w-80 truncate pr-3" title={m.real ? `${m.named} → ${m.real}` : m.named}>
        {m.named}
        {m.real && <span className="text-zinc-500"> → {m.real}</span>}
      </td>
      <td className="pr-3">
        <RequestBadge v={v} />
      </td>
      <td className="pr-3 text-right font-mono tabular-nums">{v.status ?? '–'}</td>
      <td className="pr-3 text-right font-mono tabular-nums">{formatSeconds(firstChunk(v))}</td>
      <td className={`pr-3 text-right font-mono tabular-nums ${live ? 'text-sky-300' : ''}`}>
        {formatSeconds(elapsed(v, now))}
      </td>
      <td className="pr-3 text-right font-mono tabular-nums">{v.stream ? formatCompact(v.chunks) : '–'}</td>
      <td className="pr-3 text-right font-mono tabular-nums">
        {v.usage ? `${formatCompact(v.usage.input)} / ${formatCompact(v.usage.output)}` : '–'}
      </td>
      <td className="text-right font-mono tabular-nums">{v.cost ? formatCost(v.cost.amount, v.cost.currency) : '–'}</td>
    </tr>
  )
})

/** Requests, one a row; a row opens the request. */
export function RequestTable({
  requests,
  now,
  onPick,
  empty,
}: {
  requests: RequestView[]
  now: number
  onPick: (id: string) => void
  empty: string
}) {
  if (requests.length === 0) return <p className="py-3 text-zinc-500">{empty}</p>
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-zinc-500">
          <tr>
            <th className="pb-1 font-normal">Arrived</th>
            <th className="pb-1 font-normal">Client</th>
            <th className="pb-1 font-normal">Address</th>
            <th className="pb-1 font-normal">Model</th>
            <th className="pb-1 font-normal">State</th>
            <th className="pb-1 text-right font-normal">Status</th>
            <th className="pb-1 text-right font-normal" title="Time to first chunk">
              TTFC
            </th>
            <th className="pb-1 text-right font-normal">Duration</th>
            <th className="pb-1 text-right font-normal">Chunks</th>
            <th className="pb-1 text-right font-normal">Tokens in / out</th>
            <th className="pb-1 text-right font-normal">Cost</th>
          </tr>
        </thead>
        <tbody>
          {requests.map((v) => (
            <Row key={v.id} v={v} now={now} onPick={onPick} />
          ))}
        </tbody>
      </table>
    </div>
  )
}
