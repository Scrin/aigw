import { StateDot } from '../components/badges'
import { Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import { formatBytes, formatCount, formatFull, formatUptime, humanise } from '../lib/format'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

export default function StatusPage() {
  const server = useLive((s) => s.server)
  const internals = useLive((s) => s.internals)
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
