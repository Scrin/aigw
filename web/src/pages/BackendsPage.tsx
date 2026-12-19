import { Fragment, useState } from 'react'
import type { GroupView } from '../api/types'
import { LineChart } from '../components/LineChart'
import { StateDot } from '../components/badges'
import { Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import {
  formatAgo,
  formatCompact,
  formatCosts,
  formatCount,
  formatPercent,
  formatRate,
  formatSeconds,
  humanise,
} from '../lib/format'
import { downtime, failures, meanDuration, perSecond, sum, timesOf } from '../lib/groups'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

function Counts({ title, counts }: { title: string; counts?: Record<string, number> }) {
  const entries = Object.entries(counts ?? {}).filter(([, n]) => n > 0)
  return (
    <div>
      <h3 className="mb-1 text-xs text-zinc-500">{title}</h3>
      {entries.length === 0 ? (
        <p className="text-zinc-500">none</p>
      ) : (
        <ul className="space-y-0.5">
          {entries
            .sort(([, a], [, b]) => b - a)
            .map(([k, n]) => (
              <li key={k} className="flex justify-between gap-4">
                <span>{humanise(k)}</span>
                <span className="font-mono tabular-nums">{formatCount(n)}</span>
              </li>
            ))}
        </ul>
      )}
    </div>
  )
}

export default function BackendsPage() {
  const backends = useLive((s) => s.backends)
  const groups = useLive((s) => s.groups)
  const history = useLive((s) => s.history.backends)
  const aliases = useLive((s) => s.aliases)
  const server = useLive((s) => s.server)
  const now = useNow()
  const [open, setOpen] = useState<string>()
  if (!server) return <Loading what="the backends" />
  return (
    <Panel title="Backends">
      <Table
        head={[
          'Backend',
          'Models',
          'Last poll',
          'In flight',
          'Requests/s',
          'Failed',
          'p50',
          'p95',
          'p95 first chunk',
          'Retries',
          'Tokens in / out',
          'Cost',
        ]}
        right={[1, 3, 4, 5, 6, 7, 8, 9, 10, 11]}
      >
        {backends.map((b) => {
          const g: GroupView | undefined = groups.backends[b.name]
          const lat = g?.latency
          const state = !b.ready ? 'not ready' : b.up ? (b.static ? 'static list' : 'up') : 'polls failing'
          const filtered = (b.include?.length ?? 0) > 0 || (b.exclude?.length ?? 0) > 0
          return (
            <Fragment key={b.name}>
              <tr
                className="cursor-pointer hover:bg-zinc-800/40"
                onClick={() => setOpen(open === b.name ? undefined : b.name)}
                aria-expanded={open === b.name}
              >
                <td className={td}>
                  <StateDot ok={b.ready && b.up} warn={b.ready} label={`${b.name} · ${state}`} />
                </td>
                <td className={num}>
                  {formatCount(b.models.length)}
                  {b.forward_unknown && (
                    <span
                      className="text-zinc-500"
                      title={`forwards models it doesn't list${filtered ? ', if the filter lets them through' : ''}`}
                    >
                      {' '}
                      +
                    </span>
                  )}
                </td>
                <td className={td}>
                  {b.last_poll ? (
                    <span title={`took ${formatSeconds(b.last_poll.duration)}`}>
                      {humanise(b.last_poll.outcome)}, {formatAgo(b.last_poll.at, now)}
                    </span>
                  ) : (
                    <span className="text-zinc-500">{b.static ? 'no discovery' : 'none yet'}</span>
                  )}
                </td>
                <td className={num}>{g ? formatCount(g.active) : '–'}</td>
                <td className={num}>{g ? formatRate(g.rates['1m'].requests) : '–'}</td>
                <td className={num}>{g ? formatPercent(failures(g), g.requests) : '–'}</td>
                <td className={num}>{lat?.duration_1m.n ? formatSeconds(lat.duration_1m.p50) : '–'}</td>
                <td className={num}>{lat?.duration_1m.n ? formatSeconds(lat.duration_1m.p95) : '–'}</td>
                <td className={num}>{lat?.ttfc_1m.n ? formatSeconds(lat.ttfc_1m.p95) : '–'}</td>
                <td className={num}>{g ? formatCount(sum(g.retries)) : '–'}</td>
                <td className={num}>
                  {g ? `${formatCompact(g.tokens.input)} / ${formatCompact(g.tokens.output)}` : '–'}
                </td>
                <td className={num}>{g ? formatCosts(g.cost) : '–'}</td>
              </tr>
              {open === b.name && (
                <tr>
                  <td colSpan={12} className="border-t border-zinc-800/70 bg-zinc-900/40 p-4">
                    <div className="grid gap-4 lg:grid-cols-[2fr_1fr_1fr_1fr]">
                      <LineChart
                        title={`${b.name}: requests per second`}
                        times={timesOf(history[b.name] ?? [])}
                        gap={downtime(server)}
                        format={formatRate}
                        series={[
                          {
                            name: 'ended',
                            color: 'var(--chart-1)',
                            values: perSecond(history[b.name] ?? [], server.resolution, (s) => s.requests),
                          },
                          {
                            name: 'failed',
                            color: 'var(--chart-2)',
                            values: perSecond(history[b.name] ?? [], server.resolution, (s) => s.errors),
                          },
                        ]}
                      />
                      <Counts title="Attempts by outcome" counts={g?.attempts} />
                      <Counts title="Retries by what failed" counts={g?.retries} />
                      <Counts title="Outcomes" counts={g?.outcomes} />
                    </div>
                    <div className="mt-4 grid gap-4 lg:grid-cols-[2fr_1fr_1fr]">
                      <div>
                        <h3 className="mb-1 text-xs text-zinc-500">Models ({formatCount(b.models.length)})</h3>
                        <ul className="columns-2 text-sm">
                          {b.models.map((m) => {
                            const mg = groups.models[`${b.name}/${m}`]
                            return (
                              <li key={m} className="truncate">
                                {m}
                                {mg && (
                                  <span className="text-zinc-500">
                                    {' '}
                                    · {formatCount(mg.requests)} requests, mean {formatSeconds(meanDuration(mg))}
                                  </span>
                                )}
                              </li>
                            )
                          })}
                        </ul>
                      </div>
                      <div>
                        <h3 className="mb-1 text-xs text-zinc-500">Model filter</h3>
                        {!filtered ? (
                          <p className="text-sm text-zinc-500">
                            none: every model the backend lists{b.forward_unknown && ', and every name it forwards'}
                          </p>
                        ) : (
                          <ul className="text-sm">
                            {(b.include?.length ?? 0) > 0 && (
                              <li>
                                <span className="text-zinc-500">Only: </span>
                                <span className="font-mono">{b.include!.join(', ')}</span>
                              </li>
                            )}
                            {(b.exclude?.length ?? 0) > 0 && (
                              <li>
                                <span className="text-zinc-500">Never: </span>
                                <span className="font-mono">{b.exclude!.join(', ')}</span>
                              </li>
                            )}
                          </ul>
                        )}
                        {b.forward_unknown && filtered && (
                          <p className="mt-1 text-xs text-zinc-500">
                            Names it doesn’t list are forwarded only when the filter lets them through.
                          </p>
                        )}
                        {b.static && (
                          <p className="mt-1 text-xs text-zinc-500">Its model list is static, from the config file.</p>
                        )}
                      </div>
                      <div>
                        <h3 className="mb-1 text-xs text-zinc-500">Aliases to it</h3>
                        {!aliases.some((a) => a.backend === b.name) && <p className="text-sm text-zinc-500">none</p>}
                        <ul className="text-sm">
                          {aliases
                            .filter((a) => a.backend === b.name)
                            .map((a) => (
                              <li key={a.name}>
                                <StateDot ok={a.available} label={`${a.name} → ${a.model}`} />
                              </li>
                            ))}
                        </ul>
                      </div>
                    </div>
                  </td>
                </tr>
              )}
            </Fragment>
          )
        })}
      </Table>
    </Panel>
  )
}
