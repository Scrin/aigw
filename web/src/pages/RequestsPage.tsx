import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router'
import type { RequestView } from '../api/types'
import RequestDrawer from '../components/RequestDrawer'
import { modelOf, RequestTable } from '../components/RequestTable'
import { Panel } from '../components/ui'
import { formatCount } from '../lib/format'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

/** Whether a request matches the search: its ID, trace ID, model, client or address. */
function matches(v: RequestView, q: string): boolean {
  if (!q) return true
  const m = modelOf(v)
  return [v.id, v.trace_id, m.named, m.real, v.alias, v.client, v.client_address].some((s) =>
    s?.toLowerCase().includes(q),
  )
}

const select = 'rounded-md border border-zinc-700 bg-zinc-900 px-2 py-1 text-sm text-zinc-200'

export default function RequestsPage() {
  const [params, setParams] = useSearchParams()
  const activeMap = useLive((s) => s.active)
  const recent = useLive((s) => s.recent)
  const server = useLive((s) => s.server)
  const now = useNow(250)
  const [q, setQ] = useState('')
  const view = params.get('view') === 'finished' ? 'finished' : 'active'
  const client = params.get('client') ?? ''
  const backend = params.get('backend') ?? ''
  const outcome = params.get('outcome') ?? ''
  const active = useMemo(
    () => Object.values(activeMap).sort((a, b) => Date.parse(b.arrived) - Date.parse(a.arrived)),
    [activeMap],
  )
  const all = view === 'finished' ? recent : active
  const shown = useMemo(() => {
    const needle = q.trim().toLowerCase()
    return all.filter(
      (v) =>
        (!client || v.client === client) &&
        (!backend || v.backend === backend) &&
        (!outcome || v.outcome === outcome) &&
        matches(v, needle),
    )
  }, [all, q, client, backend, outcome])
  const options = (pick: (v: RequestView) => string | undefined) =>
    [...new Set([...active, ...recent].map(pick).filter((v): v is string => !!v))].sort()
  const set = (key: string, value: string) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (value) next.set(key, value)
        else next.delete(key)
        return next
      },
      { replace: true },
    )
  const id = params.get('id')
  const picked = id ? (activeMap[id] ?? recent.find((v) => v.id === id)) : undefined
  // Not memoised: set reads the address as this render has it, and closing must keep the tab and filters.
  const close = () => set('id', '')
  const tab = (name: 'active' | 'finished', label: string) => (
    <button
      type="button"
      onClick={() => set('view', name === 'active' ? '' : name)}
      aria-pressed={view === name}
      className={`rounded-md px-3 py-1 text-sm ${view === name ? 'bg-zinc-800 text-zinc-50' : 'text-zinc-400 hover:text-zinc-200'}`}
    >
      {label}
    </button>
  )
  return (
    <>
      <Panel
        title="Requests"
        aside={
          <div className="flex gap-1">
            {tab('active', `In flight (${formatCount(active.length)})`)}
            {tab('finished', `Finished (${formatCount(recent.length)})`)}
          </div>
        }
      >
        <div className="mb-3 flex flex-wrap gap-2">
          <input
            type="search"
            placeholder="ID, trace ID, model, client or address"
            aria-label="Search"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            className={`${select} w-72`}
          />
          <select aria-label="Client" className={select} value={client} onChange={(e) => set('client', e.target.value)}>
            <option value="">every client</option>
            {options((v) => v.client).map((c) => (
              <option key={c}>{c}</option>
            ))}
          </select>
          <select
            aria-label="Backend"
            className={select}
            value={backend}
            onChange={(e) => set('backend', e.target.value)}
          >
            <option value="">every backend</option>
            {options((v) => v.backend).map((c) => (
              <option key={c}>{c}</option>
            ))}
          </select>
          {view === 'finished' && (
            <select
              aria-label="Outcome"
              className={select}
              value={outcome}
              onChange={(e) => set('outcome', e.target.value)}
            >
              <option value="">every outcome</option>
              {options((v) => v.outcome).map((c) => (
                <option key={c}>{c}</option>
              ))}
            </select>
          )}
        </div>
        <RequestTable
          requests={shown}
          now={now}
          onPick={(pid) => set('id', pid)}
          ended={view === 'finished'}
          empty={all.length ? 'No request matches.' : view === 'finished' ? 'None finished yet.' : 'Nothing in flight.'}
        />
        {view === 'finished' && server && (
          <p className="mt-3 text-xs text-zinc-500">
            The last {formatCount(server.recent_limit)} finished requests are kept (ui.recent_requests).
          </p>
        )}
      </Panel>
      {picked && <RequestDrawer v={picked} now={now} traceTemplate={server?.trace_link} onClose={close} />}
      {id && !picked && (
        <p role="status" className="mt-3 text-sm text-zinc-400">
          Request {id} is no longer kept.
        </p>
      )}
    </>
  )
}
