import { StateDot } from '../components/badges'
import { Loading, Panel } from '../components/ui'
import { num, Table, td } from '../components/Table'
import {
  formatAgo,
  formatCompact,
  formatCosts,
  formatCount,
  formatFull,
  formatPercent,
  formatRate,
  formatSeconds,
} from '../lib/format'
import { failures, meanDuration, meanTTFC, sinceText } from '../lib/groups'
import { useNow } from '../lib/now'
import { useLive } from '../store/live'

export default function ModelsPage() {
  const models = useLive((s) => s.groups.models)
  const aliasGroups = useLive((s) => s.groups.aliases)
  const aliases = useLive((s) => s.aliases)
  const server = useLive((s) => s.server)
  const now = useNow()
  if (!server) return <Loading what="the models" />
  const rows = Object.entries(models).sort(([, a], [, b]) => b.requests - a.requests)
  return (
    <div className="space-y-4">
      <Panel title="Models">
        {rows.length === 0 ? (
          <p className="text-zinc-500">No model has been asked for yet.</p>
        ) : (
          <Table
            head={[
              'Model',
              'In flight',
              'Requests/s',
              'Ended',
              'Failed',
              'Mean duration',
              'Mean first chunk',
              'Output tokens/s',
              'Tokens in / out',
              'Cost',
              'Last seen',
            ]}
            right={[1, 2, 3, 4, 5, 6, 7, 8, 9]}
          >
            {rows.map(([key, g]) => (
              <tr key={key}>
                <td className={td}>
                  {key}
                  {key.endsWith('/other') && (
                    <span className="text-zinc-500" title="names the backend forwards without listing them">
                      {' '}
                      (unlisted)
                    </span>
                  )}
                </td>
                <td className={num}>{formatCount(g.active)}</td>
                <td className={num}>{formatRate(g.rates['1m'].requests)}</td>
                <td className={num}>{formatCount(g.requests)}</td>
                <td className={num}>{formatPercent(failures(g), g.requests)}</td>
                <td className={num}>{formatSeconds(meanDuration(g))}</td>
                <td className={num}>{formatSeconds(meanTTFC(g))}</td>
                <td
                  className={num}
                  title={`output tokens over the time calls took, ${sinceText(server, formatFull(server.since))}`}
                >
                  {g.duration_sum ? formatRate(g.tokens.output / g.duration_sum) : '–'}
                </td>
                <td className={num}>{`${formatCompact(g.tokens.input)} / ${formatCompact(g.tokens.output)}`}</td>
                <td className={num}>{formatCosts(g.cost)}</td>
                <td className={td}>{formatAgo(g.last_seen, now)}</td>
              </tr>
            ))}
          </Table>
        )}
      </Panel>
      <Panel title="Aliases">
        {aliases.length === 0 ? (
          <p className="text-zinc-500">No aliases are configured.</p>
        ) : (
          <Table head={['Alias', 'Target', 'Routes now', 'Requests/s', 'Ended', 'Last seen']} right={[3, 4]}>
            {aliases.map((a) => {
              const g = aliasGroups[a.name]
              return (
                <tr key={a.name}>
                  <td className={td}>{a.name}</td>
                  <td className={td}>
                    {a.backend}/{a.model}
                  </td>
                  <td className={td}>
                    <StateDot ok={a.available} label={a.available ? 'yes' : 'no'} />
                  </td>
                  <td className={num}>{g ? formatRate(g.rates['1m'].requests) : '–'}</td>
                  <td className={num}>{g ? formatCount(g.requests) : '–'}</td>
                  <td className={td}>{formatAgo(g?.last_seen, now)}</td>
                </tr>
              )
            })}
          </Table>
        )}
      </Panel>
    </div>
  )
}
