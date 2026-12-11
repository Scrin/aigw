import { useMemo } from 'react'
import { Link, useNavigate } from 'react-router'
import { LineChart } from '../components/LineChart'
import { RequestTable } from '../components/RequestTable'
import Tile from '../components/Tile'
import { StateDot } from '../components/badges'
import { Loading, Panel } from '../components/ui'
import {
  formatCompact,
  formatCosts,
  formatCount,
  formatFull,
  formatPercent,
  formatRate,
  formatSeconds,
  formatUptime,
} from '../lib/format'
import { downtime, perSecond, sum, timesOf } from '../lib/groups'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

const latest = 10

export default function OverviewPage() {
  const server = useLive((s) => s.server)
  const g = useLive((s) => s.groups.global)
  const history = useLive((s) => s.history.global)
  const activeMap = useLive((s) => s.active)
  const recent = useLive((s) => s.recent)
  const backends = useLive((s) => s.backends)
  const now = useNow(250)
  const navigate = useNavigate()
  const active = useMemo(
    () => Object.values(activeMap).sort((a, b) => Date.parse(b.arrived) - Date.parse(a.arrived)),
    [activeMap],
  )
  if (!server || !g) return <Loading what="the live view" />
  const r1 = g.rates['1m']
  const lat = g.latency
  const res = server.resolution
  const times = timesOf(history)
  const gap = server ? downtime(server) : undefined
  // A finished request opens on the Finished tab, so closing it leaves the list it's in.
  const pick = (id: string) => navigate(`/requests?id=${encodeURIComponent(id)}`)
  const pickFinished = (id: string) => navigate(`/requests?view=finished&id=${encodeURIComponent(id)}`)
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4 xl:grid-cols-8">
        <Tile label="In flight" value={formatCount(g.active)} hint={`${formatCount(g.streams)} streaming`} />
        <Tile
          label="Requests"
          value={formatRate(r1.requests)}
          hint={`last minute; ${formatRate(g.rates['10s'].requests)} last 10 s`}
        />
        <Tile label="Errors" value={formatPercent(r1.errors, r1.requests)} hint="of requests, last minute" />
        <Tile label="Refused" value={formatRate(r1.rejected)} hint="before a backend, last minute" />
        <Tile label="Output tokens" value={formatRate(r1.output)} hint="last minute, as usage arrives" />
        <Tile label="Chunks" value={formatRate(g.rates['10s'].chunks)} hint="streamed, last 10 s: live" />
        <Tile
          label="p95 duration"
          value={formatSeconds(lat?.duration_1m.n ? lat.duration_1m.p95 : undefined)}
          hint={`last minute, ${lat?.duration_1m.n ?? 0} calls`}
        />
        <Tile
          label="p95 first chunk"
          value={formatSeconds(lat?.ttfc_1m.n ? lat.ttfc_1m.p95 : undefined)}
          hint={`last minute, ${lat?.ttfc_1m.n ?? 0} streams`}
        />
      </div>

      <Panel
        title={
          server.kept
            ? `Since ${formatFull(server.since)} (aigw up ${formatUptime(server.started, now)})`
            : `Since aigw started, ${formatUptime(server.started, now)} ago`
        }
      >
        <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm sm:grid-cols-3 lg:grid-cols-6">
          <div>
            <dt className="text-xs text-zinc-500">Requests</dt>
            <dd className="font-mono tabular-nums">
              {formatCount(g.requests)}{' '}
              <span className="text-zinc-500">({formatCount(g.requests - (g.outcomes.ok ?? 0))} failed)</span>
            </dd>
          </div>
          <div>
            <dt className="text-xs text-zinc-500">Refused</dt>
            <dd className="font-mono tabular-nums">{formatCount(sum(g.rejected))}</dd>
          </div>
          <div>
            <dt className="text-xs text-zinc-500">Input tokens</dt>
            <dd className="font-mono tabular-nums">
              {formatCompact(g.tokens.input)}{' '}
              <span className="text-zinc-500">({formatCompact(g.tokens.cache_read)} cached)</span>
            </dd>
          </div>
          <div>
            <dt className="text-xs text-zinc-500">Output tokens</dt>
            <dd className="font-mono tabular-nums">
              {formatCompact(g.tokens.output)}{' '}
              <span className="text-zinc-500">({formatCompact(g.tokens.reasoning)} reasoning)</span>
            </dd>
          </div>
          <div>
            <dt className="text-xs text-zinc-500">Chunks</dt>
            <dd className="font-mono tabular-nums">{formatCompact(g.chunks)}</dd>
          </div>
          <div>
            <dt className="text-xs text-zinc-500">Cost</dt>
            <dd className="font-mono tabular-nums">{server.costs ? formatCosts(g.cost) : 'off'}</dd>
          </div>
        </dl>
      </Panel>

      <div className="grid gap-3 lg:grid-cols-3">
        <LineChart
          title="Requests per second"
          times={times}
          gap={gap}
          format={formatRate}
          series={[
            { name: 'ended', color: 'var(--chart-1)', values: perSecond(history, res, (s) => s.requests) },
            { name: 'failed', color: 'var(--chart-2)', values: perSecond(history, res, (s) => s.errors) },
            { name: 'refused', color: 'var(--chart-neutral)', values: perSecond(history, res, (s) => s.rejected) },
          ]}
        />
        <LineChart
          title="Tokens per second"
          times={times}
          gap={gap}
          format={formatRate}
          series={[
            { name: 'in', color: 'var(--chart-3)', values: perSecond(history, res, (s) => s.input) },
            { name: 'out', color: 'var(--chart-4)', values: perSecond(history, res, (s) => s.output) },
          ]}
        />
        <LineChart
          title="In flight"
          times={times}
          gap={gap}
          format={formatCount}
          series={[
            { name: 'requests', color: 'var(--chart-5)', values: history.map((s) => s.active) },
            { name: 'streams', color: 'var(--chart-6)', values: history.map((s) => s.streams) },
          ]}
        />
      </div>

      <Panel title={`In flight (${active.length})`}>
        <RequestTable requests={active} now={now} onPick={pick} empty="Nothing in flight." />
      </Panel>

      <Panel
        title="Latest finished"
        aside={
          <Link to="/requests?view=finished" className="text-xs text-violet-300 hover:text-violet-200">
            All {formatCount(recent.length)}
          </Link>
        }
      >
        <RequestTable requests={recent.slice(0, latest)} now={now} onPick={pickFinished} empty="None yet." ended />
      </Panel>

      <Panel title="Backends">
        <ul className="flex flex-wrap gap-x-6 gap-y-2">
          {backends.map((b) => (
            <li key={b.name}>
              <Link to="/backends" className="hover:text-zinc-100">
                <StateDot ok={b.ready && b.up} warn={b.ready} label={b.name} />
              </Link>
            </li>
          ))}
        </ul>
      </Panel>
    </div>
  )
}
