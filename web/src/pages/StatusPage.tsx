import type { StoreStats, StoreView } from '../api/types'
import { StateDot } from '../components/badges'
import { Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import { formatBytes, formatCount, formatFull, formatUptime, humanise } from '../lib/format'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'
import { useSession } from '../session'
import { ResetLive } from './ClientAdmin'

/** The store, when aigw has one: what it is, whether it's up, and what it has done since aigw started. */
function StorePanel({ store, stats, now }: { store: StoreView; stats?: StoreStats; now: number }) {
  const outcomes = [...new Set(Object.values(stats?.operations ?? {}).flatMap((o) => Object.keys(o)))].sort()
  const refused = Object.entries(stats?.refused ?? {}).filter(([, n]) => n > 0)
  return (
    <Panel title="Store">
      <dl className="grid grid-cols-[13rem_1fr] gap-y-1.5 text-sm">
        <dt className="text-zinc-500">Driver</dt>
        <dd className="font-mono">{store.driver}</dd>
        <dt className="text-zinc-500">Schema version</dt>
        <dd className="font-mono tabular-nums">{store.schema_version}</dd>
        <dt className="text-zinc-500">State</dt>
        <dd>
          <StateDot ok={store.up} label={`${store.up ? 'up' : 'down'} since ${formatFull(store.since)}`} />
        </dd>
        {store.error && (
          <>
            <dt className="text-zinc-500">Error</dt>
            <dd className="text-red-300">{store.error}</dd>
          </>
        )}
        <dt className="text-zinc-500">Last check</dt>
        <dd>
          {stats?.last_ping ? `${formatFull(stats.last_ping)} (${formatUptime(stats.last_ping, now)} ago)` : 'none yet'}
        </dd>
        {stats?.size !== undefined && (
          <>
            <dt className="text-zinc-500">Size</dt>
            <dd className="font-mono tabular-nums">{formatBytes(stats.size)}</dd>
          </>
        )}
        {stats?.live && (
          <>
            <dt className="text-zinc-500">Live view kept</dt>
            <dd>
              {stats.live.last_save ? `last saved ${formatUptime(stats.live.last_save, now)} ago` : 'not saved yet'}
              {`, ${formatCount(stats.live.pending)} waiting`}
              {stats.live.failed_saves > 0 && `, ${formatCount(stats.live.failed_saves)} saves failed`}
              {stats.live.dropped > 0 && `, ${formatCount(stats.live.dropped)} dropped unsaved`}
            </dd>
          </>
        )}
        <dt className="text-zinc-500">Refused while down</dt>
        <dd>
          {refused.length === 0
            ? 'nothing'
            : refused.map(([surface, n]) => `${formatCount(n)} ${humanise(surface)}`).join(', ')}
        </dd>
      </dl>
      {outcomes.length > 0 && (
        <div className="mt-3">
          <Table head={['Operation', ...outcomes.map(humanise)]} right={outcomes.map((_, i) => i + 1)}>
            {Object.entries(stats?.operations ?? {})
              .sort(([a], [b]) => a.localeCompare(b))
              .map(([op, o]) => (
                <tr key={op}>
                  <td className={td}>{op}</td>
                  {outcomes.map((k) => (
                    <td key={k} className={num}>
                      {formatCount(o[k] ?? 0)}
                    </td>
                  ))}
                </tr>
              ))}
          </Table>
        </div>
      )}
    </Panel>
  )
}

export default function StatusPage() {
  const server = useLive((s) => s.server)
  const internals = useLive((s) => s.internals)
  const { session } = useSession()
  const now = useNow()
  if (!server || !internals) return <Loading what="aigw's status" />
  const results = [...new Set(Object.values(internals.auth).flatMap((r) => Object.keys(r)))].sort()
  return (
    <div className="grid gap-4 lg:grid-cols-2">
      <Panel title="aigw">
        <dl className="grid grid-cols-[13rem_1fr] gap-y-1.5 text-sm">
          <dt className="text-zinc-500">Version</dt>
          <dd className="font-mono">{server.version}</dd>
          <dt className="text-zinc-500">Go</dt>
          <dd className="font-mono">{server.go_version}</dd>
          <dt className="text-zinc-500">Started</dt>
          <dd>
            {formatFull(server.started)} ({formatUptime(server.started, now)} ago)
          </dd>
          <dt className="text-zinc-500">Ready</dt>
          <dd>
            <StateDot ok={server.ready} label={`${server.ready ? 'yes' : 'no'} (${humanise(server.readiness)})`} />
          </dd>
          <dt className="text-zinc-500">Shutting down</dt>
          <dd>{server.shutting_down ? 'yes' : 'no'}</dd>
          <dt className="text-zinc-500">Security relaxations</dt>
          <dd>
            {server.relaxations.length === 0 ? (
              'none'
            ) : (
              <ul>
                {server.relaxations.map((r) => (
                  <li key={r.setting}>
                    <code className="font-mono text-amber-300">{r.setting}</code>: {r.what}
                    {r.backends?.length ? ` (${r.backends.join(', ')})` : ''}
                  </li>
                ))}
              </ul>
            )}
          </dd>
        </dl>
      </Panel>
      {server.store && <StorePanel store={server.store} stats={internals.store} now={now} />}
      {session.role === 'admin' && <ResetLive />}
      <Panel title="Runtime">
        <dl className="grid grid-cols-[13rem_1fr] gap-y-1.5 text-sm">
          <dt className="text-zinc-500">Goroutines</dt>
          <dd className="font-mono tabular-nums">{formatCount(internals.runtime.goroutines)}</dd>
          <dt className="text-zinc-500">Heap</dt>
          <dd className="font-mono tabular-nums">{formatBytes(internals.runtime.heap_bytes)}</dd>
          <dt className="text-zinc-500">GC cycles</dt>
          <dd className="font-mono tabular-nums">{formatCount(internals.runtime.gc_cycles)}</dd>
          <dt className="text-zinc-500">Auth cache</dt>
          <dd className="font-mono tabular-nums">{formatCount(internals.auth_cache)} entries</dd>
          <dt className="text-zinc-500">Password checks waiting</dt>
          <dd className="font-mono tabular-nums">{formatCount(internals.password_checks_waiting)}</dd>
        </dl>
      </Panel>
      <Panel title="Credential checks">
        <Table head={['Realm', ...results.map(humanise)]} right={results.map((_, i) => i + 1)}>
          {Object.entries(internals.auth)
            .sort(([a], [b]) => a.localeCompare(b))
            .map(([realm, r]) => (
              <tr key={realm}>
                <td className={td}>{realm}</td>
                {results.map((k) => (
                  <td key={k} className={num}>
                    {formatCount(r[k] ?? 0)}
                  </td>
                ))}
              </tr>
            ))}
        </Table>
      </Panel>
      <Panel title="Telemetry export">
        <Table head={['Signal', 'Queued', 'Dropped', 'Exports', 'Failed']} right={[1, 2, 3, 4]}>
          {Object.entries(internals.telemetry)
            .sort(([a], [b]) => a.localeCompare(b))
            .map(([signal, t]) => (
              <tr key={signal}>
                <td className={td}>{signal}</td>
                <td className={num}>{formatCount(t.queue)}</td>
                <td className={num}>{formatCount(t.dropped)}</td>
                <td className={num}>{formatCount(t.exports_ok)}</td>
                <td className={num}>{formatCount(t.exports_failed)}</td>
              </tr>
            ))}
        </Table>
      </Panel>
      <Panel title="HTTP requests in flight">
        {Object.keys(internals.http_active).length === 0 ? (
          <p className="text-zinc-500">None.</p>
        ) : (
          <Table head={['Route', 'In flight']} right={[1]}>
            {Object.entries(internals.http_active)
              .sort(([a], [b]) => a.localeCompare(b))
              .map(([route, n]) => (
                <tr key={route}>
                  <td className={`${td} font-mono`}>{route}</td>
                  <td className={num}>{formatCount(n)}</td>
                </tr>
              ))}
          </Table>
        )}
      </Panel>
    </div>
  )
}
